package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/pkg/smscodec"

	"github.com/yibaiba/hideck/pkg/logger"

	"github.com/gin-gonic/gin"
)

func (s *Server) useSendSMS(c businessContext) {
	releaseOperation, allowed := s.acquireBusinessMutation(c)
	if !allowed {
		return
	}
	defer releaseOperation()
	access, authorized := s.smsAccess(c)
	if !authorized {
		return
	}

	var req sendSMSRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "参数错误: " + err.Error()})
		return
	}
	s.sendSMSRequest(c, access, req, nil)
}

type sendSMSRequest struct {
	PoolID   string `json:"pool_id"`
	NumberID string `json:"number_id"`
	DeviceID string `json:"device_id"`
	IMSI     string `json:"imsi"`
	ICCID    string `json:"iccid"`
	Phone    string `json:"phone" binding:"required"`
	Message  string `json:"message" binding:"required"`
	Encoding string `json:"encoding"`
	Purpose  string `json:"purpose"`
	ReplyID  uint   `json:"reply_to_id"`
}

func (s *Server) sendSMSRequest(c businessContext, access smsRequestAccess, req sendSMSRequest, job *db.MarketingSMSJob) {
	encoding, err := smscodec.NormalizeSMSEncoding(req.Encoding)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "短信编码参数错误: " + err.Error()})
		return
	}
	var selection smsSendSelection
	member := access.rest && access.principal.Role != identity.RoleAdmin
	legacySelector := strings.TrimSpace(req.DeviceID) != "" || strings.TrimSpace(req.IMSI) != "" || strings.TrimSpace(req.ICCID) != ""
	if member && legacySelector {
		c.JSON(http.StatusForbidden, gin.H{"status": "error", "code": "sms_device_forbidden", "message": "普通用户不能直接指定 device_id、imsi 或 iccid；请使用已授权的 pool_id"})
		return
	}
	if strings.TrimSpace(req.PoolID) != "" || member {
		if legacySelector {
			c.JSON(http.StatusBadRequest, gin.H{"status": "error", "code": "sms_selector_conflict", "message": "pool_id 不能与 device_id、imsi 或 iccid 同时使用"})
			return
		}
		var resolveErr *smsSendResolveError
		selection, resolveErr = s.resolveAuthorizedSMSSendWorker(businessRequestContext(c), access, req.PoolID, req.NumberID)
		if resolveErr != nil {
			c.JSON(resolveErr.status, gin.H{"status": "error", "code": resolveErr.code, "message": resolveErr.message})
			return
		}
	} else if s.NetworkTerminalDevice(strings.TrimSpace(req.DeviceID)) {
		selection.remoteID = strings.TrimSpace(req.DeviceID)
		selection.expectedICCID = db.CanonicalICCID(req.ICCID)
		selection.expectedIMSI = strings.TrimSpace(req.IMSI)
		d, conflict := s.verifyTerminalSMS(businessRequestContext(c), selection)
		if conflict != nil {
			c.JSON(conflict.status, gin.H{"status": "error", "code": conflict.code, "message": conflict.message})
			return
		}
		selection.expectedICCID, selection.expectedIMSI = d.ICCID, d.IMSI
	} else {
		worker, status, msg := s.resolveSMSSendWorker(req.DeviceID, req.IMSI, req.ICCID)
		if status != 0 {
			c.JSON(status, gin.H{"status": "error", "message": msg})
			return
		}
		selection.worker = worker
	}
	worker := selection.worker
	ctx := businessRequestContext(c)
	sourceICCID := selection.expectedICCID
	if sourceICCID == "" && worker != nil {
		sourceICCID = worker.CurrentICCID()
	}
	if job == nil {
		if phone := db.MarketingSMSPhone(req.Phone); phone != "" {
			switch req.Purpose {
			case "marketing":
				req.Phone = phone
				// MCP is authenticated as a platform service. Queued REST requests
				// revalidate the originating user's current account and pool access.
				queued, err := s.queueMarketingSMS(ctx, access.principal, phone, sourceICCID,
					marketingSMSRequest{Send: &req, PlatformService: !access.rest})
				if err != nil {
					status := http.StatusUnprocessableEntity
					if errors.Is(err, db.ErrSMSMarketingOptOut) {
						status = http.StatusForbidden
					}
					c.JSON(status, gin.H{"status": "error", "code": "sms_marketing_blocked", "message": err.Error()})
					return
				}
				location, _ := db.MarketingSMSLocalTime(queued.Timezone)
				c.JSON(http.StatusAccepted, gin.H{
					"status": "queued", "queue_id": queued.ID, "scheduled_at": queued.SendAt,
					"message": fmt.Sprintf("短信已排队，预计于收件人当地 %s 发送", queued.SendAt.In(location).Format("01-02 15:04")),
				})
				return
			case "reply":
				req.Phone = phone
				ok, err := db.CheckSMSReply(ctx, req.ReplyID, phone, db.CanonicalICCID(sourceICCID), access.scope)
				if err != nil || !ok {
					c.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error",
						"code": "sms_reply_requires_inbound", "message": "请使用同一收件线路回复客户发来的短信"})
					return
				}
			default:
				c.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "code": "sms_purpose_required", "message": "请选择营销短信或关联已有来信的客服回复"})
				return
			}
		}
	}
	deviceID := selection.deviceID()
	sendOpts := smscodec.SubmitOptions{Encoding: encoding}
	leaseID, reserveErr := s.reserveSMSSend(businessRequestContext(c), access, selection)
	if reserveErr != nil {
		c.JSON(reserveErr.status, gin.H{"status": "error", "code": reserveErr.code, "message": reserveErr.message})
		return
	}
	var sendErr error
	defer func() { s.releaseSMSSendLease(leaseID, sendErr) }()

	if job != nil {
		if err := verifyMarketingSMSDispatch(ctx, job, sourceICCID); err != nil {
			sendErr = err
			if errors.Is(err, errMarketingSMSRescheduled) {
				if err := rescheduleMarketingSMSDispatch(ctx, job); err == nil {
					c.JSON(http.StatusConflict, gin.H{"code": "sms_marketing_window_changed"})
					return
				}
			}
			code := "sms_marketing_blocked"
			if errors.Is(err, db.ErrSMSMarketingOptOut) {
				code = "sms_marketing_opted_out"
			}
			c.JSON(http.StatusForbidden, gin.H{"code": code, "message": err.Error()})
			return
		}
	}
	messageID := ""
	partsTotal := 1
	deliveryState := "acked"

	// A multi-part send can outlast the server's write deadline. Preserve a
	// fresh write window for the result without changing modem timeouts.
	var responseController *http.ResponseController
	if rest, ok := c.(*gin.Context); ok {
		controller := http.NewResponseController(rest.Writer)
		if err := controller.SetWriteDeadline(time.Time{}); err == nil {
			responseController = controller
		} else if !errors.Is(err, http.ErrNotSupported) {
			logger.Warn("取消短信发送等待写入超时失败", "err", err)
		}
	}
	if selection.remoteID != "" {
		result, err := s.sendTerminalSMS(businessRequestContext(c), selection, req.Phone, req.Message, sendOpts)
		sendErr = err
		if responseController != nil {
			_ = responseController.SetWriteDeadline(time.Now().Add(managedHTTPWriteTimeout))
		}
		s.respondTerminalSMS(c, selection, result, err)
		return
	}
	selector := device.SMSIdentity{ICCID: db.CanonicalICCID(req.ICCID), IMSI: strings.TrimSpace(req.IMSI)}
	if selection.poolID != "" {
		selector = device.SMSIdentity{ICCID: selection.expectedICCID, IMSI: selection.expectedIMSI}
	}
	if selector.ICCID == "" && (job != nil || req.Purpose == "reply") {
		selector.ICCID = db.CanonicalICCID(sourceICCID)
	}
	routed, err := s.pool.SendRoutedSMSForIdentity(businessRequestContext(c), worker, req.Phone, req.Message, sendOpts, selector)
	sendErr = err
	if responseController != nil {
		if err := responseController.SetWriteDeadline(time.Now().Add(managedHTTPWriteTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			logger.Warn("恢复短信响应写入超时失败", "err", err)
		}
	}
	if errors.Is(err, device.ErrSMSSelectorMismatch) {
		c.JSON(http.StatusConflict, gin.H{"status": "error", "message": err.Error()})
		return
	}
	if respondOutboundLimit(c, err) {
		return
	}
	if routed.Outcome.PartsTotal > 0 {
		partsTotal = routed.Outcome.PartsTotal
	}
	if strings.TrimSpace(routed.Outcome.DeliveryState) != "" {
		deliveryState = strings.TrimSpace(routed.Outcome.DeliveryState)
	}
	messageID = strings.TrimSpace(routed.Outcome.MessageID)
	if err != nil {
		if routed.Via == device.RoutedSMSViaCS &&
			(deliveryState == db.SMSDeliveryStateUnknown || deliveryState == db.SMSDeliveryStatePartialAck) {
			if persistErr := saveRoutedSMSRecord(routedSMSRecord{
				Identity: routed.Identity, Sender: worker.ID, Recipient: req.Phone,
				Content: req.Message, Status: db.SMSStatusSubmitUnconfirmed,
			}); persistErr != nil {
				logger.Warn("短信提交状态未确认记录入库失败", "device", deviceID, "err", persistErr)
			}
			message := "短信发送结果未知，请勿重发整条"
			if deliveryState == db.SMSDeliveryStatePartialAck {
				message = fmt.Sprintf("短信仅确认提交 %d/%d 段，请勿重发整条", routed.PartsConfirmed, partsTotal)
			} else if routed.PartsConfirmed > 0 {
				message = fmt.Sprintf("短信已确认提交 %d/%d 段，整体结果未知，请勿重发整条", routed.PartsConfirmed, partsTotal)
			}
			c.JSON(http.StatusAccepted, gin.H{
				"status":          "uncertain",
				"message":         message,
				"device":          deviceID,
				"phone":           req.Phone,
				"destination":     routed.Destination,
				"message_id":      messageID,
				"parts_total":     partsTotal,
				"parts_confirmed": routed.PartsConfirmed,
				"delivery_state":  deliveryState,
				"pool_id":         selection.poolID,
				"number_id":       selection.numberID,
			})
			return
		}
		if routed.Via == device.RoutedSMSViaVoWiFi || routed.FellBackToCS {
			deliveryState = "failed"
			recordErr := device.RecordVoWiFiSMSSendFailure(s.pool, device.VoWiFiSMSSendFailure{
				DeviceID: deviceID, Target: req.Phone, Content: req.Message,
				Identity: routed.Identity, IdentityRead: routed.IdentityRead, At: time.Now(),
			})
			if recordErr != nil {
				logger.Warn("VoWiFi 短信发送失败记录入库失败", "device", deviceID, "err", recordErr)
			}
			c.JSON(http.StatusInternalServerError, gin.H{
				"status":         "error",
				"message":        "VoWiFi 短信发送失败: " + err.Error(),
				"device":         deviceID,
				"phone":          req.Phone,
				"destination":    routed.Destination,
				"message_id":     messageID,
				"parts_total":    partsTotal,
				"delivery_state": deliveryState,
			})
			return
		}
		if persistErr := saveRoutedSMSRecord(routedSMSRecord{
			Identity: routed.Identity, Sender: worker.ID, Recipient: req.Phone,
			Content: req.Message, Status: 3,
		}); persistErr != nil {
			logger.Warn("短信发送失败记录入库失败", "device", deviceID, "err", persistErr)
		}
		c.JSON(http.StatusInternalServerError, gin.H{
			"status":      "error",
			"message":     "发送失败: " + err.Error(),
			"device":      deviceID,
			"phone":       req.Phone,
			"destination": routed.Destination,
		})
		return
	}
	if routed.Via == device.RoutedSMSViaCS {
		if routed.FellBackToCS {
			deliveryState = "acked"
		}
		if persistErr := saveRoutedSMSRecord(routedSMSRecord{
			Identity: routed.Identity, Sender: worker.ID, Recipient: req.Phone,
			Content: req.Message, Status: 2,
		}); persistErr != nil {
			logger.Warn("短信发送成功但入库失败", "device", deviceID, "err", persistErr)
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"status":         "ok",
		"message":        "短信已提交",
		"device":         deviceID,
		"phone":          req.Phone,
		"destination":    routed.Destination,
		"message_id":     messageID,
		"parts_total":    partsTotal,
		"delivery_state": deliveryState,
		"pool_id":        selection.poolID,
		"number_id":      selection.numberID,
	})
}

func (s *Server) useSMSDelivery(c businessContext) {
	access, ok := s.smsAccess(c)
	if !ok {
		return
	}
	messageID := strings.TrimSpace(c.Param("message_id"))
	if messageID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "message_id 不能为空"})
		return
	}
	if s.pool == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": "服务未就绪"})
		return
	}
	var stored *db.SMSDeliveryStatus
	if !access.scope.Unrestricted() {
		var storedErr error
		stored, storedErr = db.GetSMSDeliveryStatusScoped(access.scope, messageID)
		if storedErr != nil {
			c.JSON(http.StatusNotFound, gin.H{"status": "error", "message": "未找到对应短信投递记录"})
			return
		}
	}
	services := s.pool.GetAllVoWiFiApps()
	for _, svc := range services {
		if svc == nil {
			continue
		}
		status, err := svc.GetSMSDeliveryStatusContext(businessRequestContext(c), messageID)
		if err != nil {
			continue
		}
		c.JSON(http.StatusOK, gin.H{"status": "ok", "delivery": status})
		return
	}
	if stored == nil {
		stored, _ = db.GetSMSDeliveryStatus(messageID)
	}
	if stored == nil {
		c.JSON(http.StatusNotFound, gin.H{"status": "error", "message": "未找到对应短信投递记录"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok", "delivery": stored})
}
