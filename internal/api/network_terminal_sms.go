package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/iniwex5/vowifi-go/runtimehost/messaging"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/logger"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

const terminalSMSSubmit = "business.sms.submit"
const terminalSMSInbox = "business.sms.inbox"
const terminalSMSPageSize = 16

type terminalSMSRequest struct {
	Phone, Message, ICCID, IMSI string
	Options                     smscodec.SubmitOptions
}

type terminalSMSResult struct {
	Phone             string
	Destination       string
	MessageID         string
	DeliveryState     string
	PartsTotal        int
	PartsConfirmed    int
	Status            int
	SubmissionUnknown bool
}

func (s *Server) verifyTerminalSMS(ctx context.Context, selection smsSendSelection) (terminalDeviceResource, *smsSendResolveError) {
	d, ok := s.terminalDeviceResource(ctx, selection.remoteID)
	switch {
	case !ok || !d.Online || !d.VoiceBridge:
		return d, &smsSendResolveError{http.StatusConflict, "sms_device_offline", "所选插卡终端或设备不在线"}
	case d.Switching:
		return d, &smsSendResolveError{http.StatusConflict, "sms_profile_switching", "设备正在切换 SIM Profile，请稍后重试"}
	case d.ICCID == "" || d.IMSI == "" || !s.uniqueNetworkTerminalSIM(ctx, selection.remoteID, d.ICCID) ||
		(selection.expectedICCID != "" && !sameICCID(selection.expectedICCID, d.ICCID)) ||
		(selection.expectedIMSI != "" && selection.expectedIMSI != d.IMSI):
		return d, &smsSendResolveError{http.StatusConflict, "sms_profile_inactive", "设备当前 SIM 与所选线路不一致"}
	default:
		return s.projectCloudSIMVoice(d), nil
	}
}

func (s *Server) sendTerminalSMS(ctx context.Context, selection smsSendSelection, phone, message string, opts smscodec.SubmitOptions) (terminalSMSResult, error) {
	result := terminalSMSResult{Phone: phone}
	if err := s.pool.CheckSMSWindow(); err != nil {
		return result, err
	}
	id, local, ok := terminal.ParseDeviceKey(selection.remoteID)
	if !ok {
		return result, terminal.ErrOffline
	}
	gen := s.networkTerminals.ConnectionGeneration(id)
	if gen == 0 {
		return result, terminal.ErrOffline
	}
	d, conflict := s.verifyTerminalSMS(ctx, selection)
	if conflict != nil {
		return result, conflict
	}
	if s.IsCloudSIMVoiceDevice(d.ID) {
		return s.sendCloudSIMSMS(ctx, d, gen, phone, message, opts)
	}
	body, err := json.Marshal(terminalSMSRequest{Phone: phone, Message: message, ICCID: d.ICCID, IMSI: d.IMSI, Options: opts})
	if err != nil || len(body) > maxTerminalBody {
		return result, errors.New("短信内容过长或编码有误")
	}
	reply, err := s.networkTerminals.CallGeneration(ctx, id, gen, terminal.Request{Operation: terminalSMSSubmit, DeviceID: local, Body: body})
	if err != nil {
		result.SubmissionUnknown = !errors.Is(err, terminal.ErrBusy) && !errors.Is(err, terminal.ErrOffline)
		return result, err
	}
	if reply.Status != http.StatusOK || json.Unmarshal(reply.Body, &result) != nil {
		result.SubmissionUnknown = reply.Status != http.StatusBadRequest && reply.Status != http.StatusConflict
		return result, errors.New("插卡终端未返回短信提交状态")
	}
	if result.Status == 0 {
		return result, errors.New("远端终端拒绝提交短信")
	}
	err = db.SaveSMSForIdentity(db.SMSRecord{
		Identity: db.SMSIdentity{ICCID: d.ICCID, IMSI: d.IMSI}, LocalPhone: d.Number,
		Sender: d.Number, Recipient: phone, Content: message, Type: 2, Status: result.Status, Timestamp: time.Now(),
	})
	if err != nil {
		logger.Warn("保存远端短信记录失败", "device", selection.remoteID, "error", err)
	}
	return result, nil
}

func (s *Server) sendCloudSIMSMS(ctx context.Context, route terminalDeviceResource, generation uint64, phone, message string, options smscodec.SubmitOptions) (terminalSMSResult, error) {
	destination := device.NormalizeRoutedSMSDestination(phone, device.PhoneNumberRegionForIMSI(route.IMSI))
	result := terminalSMSResult{Phone: phone, Destination: destination}
	if s.cloudSIMSMSSend == nil {
		return result, messaging.ErrSMSNotReady
	}
	owner := terminal.SIMIdentity{ICCID: route.ICCID, IMSI: route.IMSI}
	outcome, err := s.cloudSIMSMSSend(ctx, route.ID, generation, owner, destination, message, options)
	result.MessageID = outcome.MessageID
	result.PartsTotal = outcome.PartsTotal
	result.DeliveryState = outcome.DeliveryState
	if outcome.MessageID != "" {
		if delivery, lookupErr := db.GetSMSDeliveryStatus(outcome.MessageID); lookupErr == nil {
			result.PartsConfirmed = delivery.Acks
			result.DeliveryState = delivery.State
		}
	}
	if err == nil {
		// The IMS dispatcher records successful submissions and publishes inbox events.
		result.Status = 2
		return result, nil
	}
	if result.DeliveryState == db.SMSDeliveryStateUnknown || result.DeliveryState == db.SMSDeliveryStatePartialAck ||
		result.PartsConfirmed > 0 || outcome.SIPCode >= 200 && outcome.SIPCode < 300 {
		result.Status, result.SubmissionUnknown = db.SMSStatusSubmitUnconfirmed, true
	} else if result.MessageID != "" {
		result.Status = 3
	}
	if result.Status != 0 {
		if saveErr := db.SaveSMSForIdentity(db.SMSRecord{
			Identity: db.SMSIdentity{ICCID: owner.ICCID, IMSI: owner.IMSI}, LocalPhone: route.Number,
			Sender: route.Number, Recipient: destination, Content: message,
			Type: 2, Status: result.Status, Timestamp: time.Now(),
		}); saveErr != nil {
			logger.Warn("云端 IMS 短信结果入库失败", "device", route.ID, "err", saveErr)
		}
	}
	return result, err
}

func (s *Server) handleTerminalSMSSubmit(ctx context.Context, req terminal.Request) terminal.Reply {
	var input terminalSMSRequest
	if len(req.Body) > maxTerminalBody || json.Unmarshal(req.Body, &input) != nil || input.ICCID == "" || input.IMSI == "" {
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	if s.pool == nil {
		return terminal.Reply{Status: http.StatusConflict}
	}
	worker := s.pool.GetWorker(req.DeviceID)
	if worker == nil || !worker.GetCachedHealthy() {
		return terminal.Reply{Status: http.StatusConflict}
	}
	routed, err := s.pool.SendRoutedSMSForIdentity(ctx, worker, input.Phone, input.Message, input.Options,
		device.SMSIdentity{ICCID: input.ICCID, IMSI: input.IMSI})
	result := terminalSMSResult{
		Phone: input.Phone, Destination: routed.Destination, MessageID: routed.Outcome.MessageID,
		DeliveryState: routed.Outcome.DeliveryState, PartsTotal: max(1, routed.Outcome.PartsTotal),
		PartsConfirmed: routed.PartsConfirmed,
	}
	switch {
	case err == nil:
		result.Status = 2
		if result.DeliveryState == "" || routed.FellBackToCS {
			result.DeliveryState = "acked"
		}
	case result.DeliveryState == db.SMSDeliveryStateUnknown || result.DeliveryState == db.SMSDeliveryStatePartialAck:
		result.Status, result.SubmissionUnknown = db.SMSStatusSubmitUnconfirmed, true
	case errors.Is(err, device.ErrSMSSelectorMismatch):
		return terminal.Reply{Status: http.StatusConflict}
	default:
		result.Status, result.DeliveryState = 3, "failed"
	}
	body, _ := json.Marshal(result)
	return terminal.Reply{Status: http.StatusOK, Body: body}
}

func (s *Server) respondTerminalSMS(c businessContext, selection smsSendSelection, result terminalSMSResult, err error) {
	status, code, message := http.StatusOK, "ok", "短信已提交"
	switch {
	case result.SubmissionUnknown:
		status, code, message = http.StatusAccepted, "uncertain", "短信提交结果未知，请勿重复发送整条"
	case errors.Is(err, messaging.ErrSMSNotReady):
		status, code, message = http.StatusServiceUnavailable, "sms_ims_unavailable", "云端 IMS 短信尚未就绪"
	case errors.Is(err, device.ErrSMSSelectorMismatch):
		status, code, message = http.StatusConflict, "sms_profile_inactive", "设备当前 SIM 已变更"
	case err != nil:
		if respondOutboundLimit(c, err) {
			return
		}
		status, code, message = http.StatusServiceUnavailable, "error", "短信提交失败"
	case result.Status != 2:
		status, code, message = http.StatusBadGateway, "error", "远端线路发送短信失败"
	}
	c.JSON(status, gin.H{"status": code, "message": message, "device": selection.remoteID,
		"phone": result.Phone, "destination": result.Destination, "message_id": result.MessageID,
		"parts_total": result.PartsTotal, "parts_confirmed": result.PartsConfirmed, "delivery_state": result.DeliveryState,
		"pool_id": selection.poolID, "number_id": selection.numberID,
	})
}

func (s *Server) handleTerminalSMSInbox(ctx context.Context, req terminal.Request) terminal.Reply {
	after, err := strconv.ParseUint(req.Params["after"], 10, strconv.IntSize)
	if err != nil || req.DeviceID != "" {
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	rows, err := db.ListTerminalIncomingSMS(ctx, uint(after), terminalSMSPageSize)
	if err != nil {
		return terminal.Reply{Status: http.StatusServiceUnavailable}
	}
	body, err := json.Marshal(rows)
	if err != nil || len(body) > maxTerminalBody {
		return terminal.Reply{Status: http.StatusBadGateway}
	}
	return terminal.Reply{Status: http.StatusOK, Body: body}
}

// RunNetworkTerminalSMS replays durable inbox rows into the center, including
// messages received while the terminal connection was interrupted.
func (s *Server) RunNetworkTerminalSMS(ctx context.Context) {
	if s.networkTerminals == nil {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		for _, node := range s.networkTerminals.List() {
			if ctx.Err() != nil {
				return
			}
			if node.Online {
				if err := s.syncTerminalSMS(ctx, node.ID); err != nil && !errors.Is(err, terminal.ErrOffline) {
					logger.Warn("同步终端短信失败", "terminal", node.ID, "err", err)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) syncTerminalSMS(parent context.Context, id string) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	after, err := db.ReadTerminalSMSCursor(ctx, id)
	if err != nil {
		return err
	}
	reply, err := s.networkTerminals.Call(ctx, id, terminal.Request{
		Operation: terminalSMSInbox, Params: map[string]string{"after": strconv.FormatUint(uint64(after), 10)},
	})
	if err != nil {
		return err
	}
	if reply.Status == http.StatusBadRequest { // An older terminal cannot replay its inbox yet.
		return nil
	}
	var rows []db.SMS
	if reply.Status != http.StatusOK || len(reply.Body) > maxTerminalBody || json.Unmarshal(reply.Body, &rows) != nil || len(rows) > terminalSMSPageSize {
		return errors.New("invalid terminal SMS inbox")
	}
	for _, row := range rows {
		if row.ID <= after || row.Type != 1 || strings.TrimSpace(row.ICCID) == "" || strings.TrimSpace(row.IMSI) == "" {
			return errors.New("invalid terminal SMS identity or cursor")
		}
		after = row.ID
	}
	if err := db.ImportTerminalIncomingSMS(ctx, id, rows); err != nil {
		return err
	}
	s.matchTerminalBalanceSMS(ctx, id, rows)
	return nil
}
