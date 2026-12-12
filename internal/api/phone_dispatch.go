package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/billing"
	"github.com/yibaiba/hideck/internal/calltasks"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/outbound"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

const dispatchPreparationTimeout = 2 * time.Minute

type dispatchCallRequest struct {
	PoolID            string `json:"pool_id"`
	NumberID          string `json:"number_id"`
	Callee            string `json:"callee"`
	MediaID           string `json:"media_id"`
	DestinationRegion string `json:"destination_region"`
	CallTaskItemID    string `json:"call_task_item_id"`
	CallTaskSequence  bool   `json:"call_task_sequence"`
}

type dispatchAttemptError struct {
	code string
	err  error
}

func (e dispatchAttemptError) Error() string { return e.err.Error() }
func (e dispatchAttemptError) Unwrap() error { return e.err }

func (s *Server) registerDispatchRoutes(api *gin.RouterGroup) {
	api.GET("/phone/dispatch-status", s.handlePhoneDispatchStatus)
	api.POST("/phone/call-requests", s.handleDispatchCallRequest)
}

func (s *Server) handlePhoneDispatchStatus(c *gin.Context) {
	principal, ok := CurrentPrincipal(c)
	if !ok {
		writeDispatchError(c, http.StatusUnauthorized, "unauthorized", "未授权")
		return
	}
	if s.resourceInitErr != nil || s.resourceCatalog == nil || s.dispatcher == nil || s.phone == nil || s.pool == nil {
		writeDispatchError(c, http.StatusServiceUnavailable, "dispatch_unavailable", "线路调度服务暂不可用")
		return
	}
	admin := principal.Role == identity.RoleAdmin
	if !admin && !s.requireBilling(c) {
		return
	}
	if err := s.reconcileLiveNumberLocations(c.Request.Context()); err != nil {
		writeDispatchError(c, http.StatusInternalServerError, "dispatch_unavailable", "读取线路状态失败")
		return
	}
	access, pools, err := s.memberPoolViews(c.Request.Context(), principal.UserID)
	if err != nil {
		writeDispatchError(c, http.StatusInternalServerError, "dispatch_unavailable", "读取外呼权限失败")
		return
	}
	type dialLine struct {
		ID     string `json:"id"`
		Number string `json:"number"`
		Label  string `json:"label,omitempty"`
	}
	lines := make([]dialLine, 0)
	if access.Subscription != nil {
		for _, line := range access.Subscription.Lines {
			lines = append(lines, dialLine{line.NumberID, line.Number, line.Label})
		}
	}
	authorized := admin && len(pools) > 0
	if access.Subscription != nil {
		for _, pool := range pools {
			if len(pool.Members) > 0 {
				authorized = true
				break
			}
		}
	}
	var nextNumberID string
	var byCountry bool
	var dialCountries []dialCountryOption
	if authorized && !admin {
		routing, routingErr := s.billing.Routing(c.Request.Context(), principal.UserID)
		if routingErr != nil {
			respondBillingError(c, routingErr)
			return
		}
		byCountry = routing.NANPOnly || routing.CountryRouting || routing.CanadaFromUS || len(access.Subscription.Lines) > 1
		var nanpNumbers []string
		if routing.NANPOnly {
			nanpNumbers = nanpNumberIDs(access.Subscription.Lines)
			lines = slices.DeleteFunc(lines, func(line dialLine) bool { return !slices.Contains(nanpNumbers, line.ID) })
			authorized = slices.ContainsFunc(pools, func(pool resourcecatalog.NumberPoolView) bool {
				return slices.ContainsFunc(pool.Members, func(member resourcecatalog.NumberPoolMemberView) bool {
					return slices.Contains(nanpNumbers, member.Number.ID)
				})
			})
			if authorized {
				dialCountries = []dialCountryOption{{Region: "US", Name: "北美编号区", Code: 1}}
			}
		} else if byCountry {
			dialCountries = dialCountryOptions(access.Subscription.Lines, routing.CanadaFromUS)
		}
		candidates, err := s.buildDispatchCandidates(c.Request.Context(), false, pools...)
		if routing.NANPOnly {
			candidates = slices.DeleteFunc(candidates, func(candidate dispatch.Candidate) bool {
				return !slices.Contains(nanpNumbers, candidate.NumberID)
			})
		}
		if err == nil {
			nextNumberID, err = s.dispatcher.NextLeastRecentlyUsedNumber(c.Request.Context(), principal.UserID, candidates)
		}
		if err != nil {
			writeDispatchError(c, http.StatusInternalServerError, "dispatch_unavailable", "读取线路状态失败")
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"authorized": authorized, "managed": access.Managed, "lines": lines, "next_number_id": nextNumberID,
		"country_routing": byCountry, "dial_countries": dialCountries})
}

func (s *Server) handleDispatchCallRequest(c *gin.Context) {
	principal, ok := CurrentPrincipal(c)
	if !ok {
		writeDispatchError(c, http.StatusUnauthorized, "unauthorized", "未授权")
		return
	}
	if s.resourceInitErr != nil || s.resourceCatalog == nil || s.dispatcher == nil || s.phone == nil || s.pool == nil {
		writeDispatchError(c, http.StatusServiceUnavailable, "dispatch_unavailable", "线路调度服务暂不可用")
		return
	}
	var request dispatchCallRequest
	if !decodePhoneJSON(c, &request) {
		return
	}
	request.PoolID = strings.TrimSpace(request.PoolID)
	request.NumberID = strings.TrimSpace(request.NumberID)
	request.Callee = strings.TrimSpace(request.Callee)
	request.MediaID = strings.TrimSpace(request.MediaID)
	admin := principal.Role == identity.RoleAdmin
	if request.Callee == "" || request.MediaID == "" {
		writeDispatchError(c, http.StatusBadRequest, "invalid_request", "目标号码和媒体会话不能为空")
		return
	}
	attempt := trackOutboundAttempt(c, principal.UserID, &request)
	defer attempt.recordFailure(c)
	if admin && request.PoolID == "" {
		writeDispatchError(c, http.StatusBadRequest, "invalid_request", "请先选择号码池")
		return
	}

	ctx := c.Request.Context()
	if request.CallTaskSequence && request.CallTaskItemID == "" {
		respondCallTaskError(c, calltasks.ErrInvalid)
		return
	}
	if request.CallTaskItemID != "" {
		if db.DB == nil {
			respondCallTaskError(c, gorm.ErrInvalidDB)
			return
		}
		if err := calltasks.CheckDial(ctx, db.DB, principal.UserID, request.CallTaskItemID, request.Callee, request.CallTaskSequence); err != nil {
			respondCallTaskError(c, err)
			return
		}
	}
	if err := s.reconcileLiveNumberLocations(ctx); err != nil {
		writeDispatchError(c, http.StatusInternalServerError, "dispatch_unavailable", "读取线路状态失败")
		return
	}
	automatic := !admin && request.NumberID == ""
	var poolViews []resourcecatalog.NumberPoolView
	var countryNumbers []string
	var nanpOnly bool
	if admin {
		pool, err := s.resourceCatalog.GetNumberPool(ctx, request.PoolID, principal.UserID, true)
		if err != nil {
			if errors.Is(err, resourcecatalog.ErrNotFound) || errors.Is(err, gorm.ErrRecordNotFound) {
				writeDispatchError(c, http.StatusForbidden, "forbidden_pool", "当前账号暂无可用外呼授权")
				return
			}
			writeDispatchError(c, http.StatusInternalServerError, "dispatch_unavailable", "读取号码池失败")
			return
		}
		poolViews = []resourcecatalog.NumberPoolView{pool}
	} else {
		if !s.requireBilling(c) {
			return
		}
		access, pools, err := s.memberPoolViews(ctx, principal.UserID)
		if err != nil {
			respondBillingError(c, err)
			return
		}
		if access.Subscription == nil {
			respondBillingError(c, billing.ErrSubscriptionInactive)
			return
		}
		request.PoolID = ""
		if !automatic {
			for _, line := range access.Subscription.Lines {
				if line.NumberID == request.NumberID {
					request.PoolID = line.PoolID
					break
				}
			}
			if request.PoolID == "" {
				respondBillingError(c, billing.ErrForbidden)
				return
			}
		}
		routing, err := s.billing.Routing(ctx, principal.UserID)
		if err != nil {
			respondBillingError(c, err)
			return
		}
		nanpOnly = routing.NANPOnly
		if nanpOnly {
			destination, err := resolveNANPDestination(request.Callee)
			if err != nil {
				respondManagedOutboundError(c, err)
				return
			}
			request.Callee = destination
			countryNumbers = nanpNumberIDs(access.Subscription.Lines)
			if len(countryNumbers) == 0 {
				writeDispatchError(c, http.StatusConflict, "destination_country_unavailable", "套餐暂无可用的 +1 主叫线路")
				return
			}
			if request.NumberID != "" && !slices.Contains(countryNumbers, request.NumberID) {
				writeDispatchError(c, http.StatusBadRequest, "caller_country_mismatch", "请选择套餐内的 +1 主叫号码，或使用自动选线")
				return
			}
		} else if routing.CountryRouting || routing.CanadaFromUS || (automatic && len(access.Subscription.Lines) > 1) {
			choice := request.DestinationRegion
			if automatic && !routing.CountryRouting && strings.TrimSpace(choice) == "" &&
				!strings.HasPrefix(request.Callee, "+") && !strings.HasPrefix(request.Callee, "00") {
				if countries := dialCountryOptions(access.Subscription.Lines, routing.CanadaFromUS); len(countries) == 1 {
					choice = countries[0].Region
				}
			}
			destination, region, err := resolveDialCountry(request.Callee, choice)
			if err == nil {
				request.Callee = destination
				countryNumbers, err = authorizedCountryNumbers(access.Subscription.Lines, region, request.NumberID, routing.CanadaFromUS)
			}
			if err != nil {
				respondManagedOutboundError(c, err)
				return
			}
		}
		poolViews = pools
	}

	candidates, err := s.buildDispatchCandidates(ctx, !automatic, poolViews...)
	if err != nil {
		writeDispatchError(c, http.StatusInternalServerError, "dispatch_unavailable", "读取线路状态失败")
		return
	}
	noResourceCode, noResource := "no_resource", "当前没有可分配的外呼线路"
	if len(countryNumbers) > 0 {
		noResourceCode, noResource = "destination_country_unavailable", "该国家或地区暂无可用线路"
		if nanpOnly {
			noResource = "暂无可用的 +1 主叫线路"
		}
		candidates = slices.DeleteFunc(candidates, func(candidate dispatch.Candidate) bool {
			return !slices.Contains(countryNumbers, candidate.NumberID)
		})
	}
	if !admin && !automatic {
		selected := candidates[:0]
		for _, candidate := range candidates {
			if candidate.NumberID == request.NumberID && candidate.PoolID == request.PoolID {
				selected = append(selected, candidate)
			}
		}
		candidates = selected
		if len(candidates) > 0 {
			line := candidates[0]
			switch {
			case line.Busy:
				writeDispatchError(c, http.StatusConflict, "number_busy", "所选主叫号码正在使用")
				return
			case !line.Online || line.Faulted:
				writeDispatchError(c, http.StatusConflict, "number_unavailable", "所选主叫号码离线或线路异常")
				return
			case !line.Enabled:
				writeDispatchError(c, http.StatusConflict, "number_disabled", "所选主叫号码已停用")
				return
			}
		}
	}
	if len(candidates) == 0 {
		writeDispatchError(c, http.StatusConflict, noResourceCode, noResource)
		return
	}

	var lastAttempt dispatchAttemptError
	var numberLimit *outbound.LimitedError
	poolsByID := make(map[string]resourcecatalog.NumberPoolView, len(poolViews))
	for _, pool := range poolViews {
		poolsByID[pool.ID] = pool
	}
	candidates, err = filterDestinationCandidates(candidates, poolsByID, request.Callee)
	if err != nil {
		respondManagedOutboundError(c, err)
		return
	}
	for preparationFailures := 0; preparationFailures < 2 && len(candidates) > 0; {
		var reservation dispatch.Reservation
		var reserveErr error
		if admin {
			reservation, reserveErr = s.dispatcher.Reserve(ctx, dispatch.ReserveInput{
				UserID: principal.UserID, PoolID: request.PoolID, Callee: request.Callee,
			}, candidates)
		} else if automatic {
			reservation, reserveErr = s.dispatcher.ReserveLeastRecentlyUsed(ctx, principal.UserID, request.Callee, candidates)
		} else {
			reservation, reserveErr = s.dispatcher.ReserveAutomatic(ctx, principal.UserID, request.Callee, candidates)
		}
		if reserveErr != nil {
			if errors.Is(reserveErr, dispatch.ErrNoResource) && numberLimit != nil {
				respondOutboundLimit(c, numberLimit)
				return
			}
			if errors.Is(reserveErr, dispatch.ErrNoResource) && len(countryNumbers) > 0 {
				writeDispatchError(c, http.StatusConflict, noResourceCode, noResource)
				return
			}
			writeDispatchReserveError(c, reserveErr)
			return
		}
		if err := s.resourceCatalog.RecordAudit(c.Request.Context(), principal.UserID, "dispatch.allocated", "call_request", reservation.Request.ID, map[string]any{
			"pool_id": reservation.Lease.PoolID, "device_id": reservation.Lease.DeviceID,
			"card_id": reservation.Lease.CardID, "profile_id": reservation.Lease.ProfileID,
			"number_id": reservation.Lease.NumberID,
		}); err != nil {
			logger.Warn("记录线路分配审计失败", "request_id", reservation.Request.ID, "err", err)
		}

		member, found := dispatchMember(poolsByID[reservation.Lease.PoolID], reservation.Lease.NumberID)
		if !found {
			_ = s.dispatcher.Release(c.Request.Context(), reservation.Lease.ID, "no_resource", "selected number is no longer in the pool")
			writeDispatchError(c, http.StatusConflict, "no_resource", "已选线路不再属于该号码池")
			return
		}

		lease, prepareErr := s.prepareDispatchLease(c.Request.Context(), reservation.Lease, member)
		if prepareErr != nil {
			if !errors.As(prepareErr, &lastAttempt) {
				lastAttempt = dispatchAttemptError{code: "dispatch_unavailable", err: prepareErr}
			}
			_ = s.dispatcher.Release(c.Request.Context(), reservation.Lease.ID, lastAttempt.code, lastAttempt.err.Error())
			candidates = excludeDispatchCard(candidates, reservation.Lease.CardID)
			preparationFailures++
			continue
		}

		destination, err := s.currentOutboundDestination(ctx, lease.NumberID, request.Callee, member.Profile.IMSI)
		if err != nil {
			_ = s.dispatcher.Release(ctx, lease.ID, dispatchErrorCode(err), err.Error())
			respondManagedOutboundError(c, err)
			return
		}

		if !admin {
			if err := s.billing.Capture(ctx, principal.UserID, lease.PoolID, lease.NumberID, lease.RequestID, true); err != nil {
				_ = s.dispatcher.Release(ctx, lease.ID, "billing_denied", err.Error())
				respondBillingError(c, err)
				return
			}
		}

		call, dialErr := s.phone.StartCallScoped(phone.AccessScope{UserID: principal.UserID, Administrator: admin}, phone.StartCallRequest{
			Owner: principal.UserID, DeviceID: lease.DeviceID, Callee: request.Callee, DialDestination: destination,
			MediaID: request.MediaID, Lease: phoneLease(c), PoolID: lease.PoolID,
			CardID: lease.CardID, ProfileID: lease.ProfileID, NumberID: lease.NumberID,
			SourceNumber: member.Number.E164, ExpectedICCID: member.Profile.ICCID, RequestID: lease.RequestID, ResourceLeaseID: lease.ID,
			CallTaskItemID: request.CallTaskItemID, CallTaskSequence: request.CallTaskSequence,
		})
		attempt.callCreated = strings.TrimSpace(call.CallID) != ""
		if dialErr != nil && strings.TrimSpace(call.CallID) == "" {
			if !admin {
				if err := s.billing.DiscardUndialed(ctx, lease.RequestID); err != nil {
					logger.Warn("清理未拨通的计费预留失败", "request_id", lease.RequestID, "err", err)
				}
			}
			var limited *outbound.LimitedError
			if errors.As(dialErr, &limited) && limited.Reason == "source_number_daily" {
				if err := s.dispatcher.Release(ctx, lease.ID, "call_rate_limited", dialErr.Error()); err != nil {
					writeDispatchError(c, http.StatusInternalServerError, "dispatch_unavailable", "释放已达额度的线路失败")
					return
				}
				if numberLimit == nil || limited.RetryAfter < numberLimit.RetryAfter {
					numberLimit = limited
				}
				candidates = excludeDispatchNumber(candidates, lease.NumberID)
				continue
			}
			_ = s.dispatcher.Release(c.Request.Context(), lease.ID, "dial_failed", dialErr.Error())
			writeDispatchError(c, http.StatusBadGateway, "dial_failed", dialErr.Error())
			return
		}
		if err := s.dispatcher.BindCall(c.Request.Context(), lease.ID, call.CallID); err != nil {
			_ = s.phone.Hangup(c.Request.Context(), principal.UserID, call.CallID, phoneLease(c))
			_ = s.dispatcher.Release(c.Request.Context(), lease.ID, "dispatch_bind_failed", err.Error())
			writeDispatchError(c, http.StatusInternalServerError, "dispatch_unavailable", "通话已建立但线路绑定失败")
			return
		}
		if updated, err := s.dispatcher.Transition(c.Request.Context(), lease.ID, lease.Version, dispatch.LeaseDialing); err == nil {
			lease = updated
		}
		response := gin.H{"status": "ok", "request": reservation.Request, "lease": lease, "call": call}
		if dialErr != nil {
			response["warning"] = dialErr.Error()
		}
		c.JSON(http.StatusAccepted, response)
		return
	}

	if lastAttempt.err != nil {
		writeDispatchError(c, http.StatusBadGateway, lastAttempt.code, lastAttempt.err.Error())
		return
	}
	if numberLimit != nil {
		respondOutboundLimit(c, numberLimit)
		return
	}
	writeDispatchError(c, http.StatusConflict, noResourceCode, noResource)
}

func (s *Server) dispatchCandidates(ctx context.Context, pools ...resourcecatalog.NumberPoolView) ([]dispatch.Candidate, error) {
	return s.buildDispatchCandidates(ctx, true, pools...)
}

func (s *Server) buildDispatchCandidates(ctx context.Context, rankByUsage bool, pools ...resourcecatalog.NumberPoolView) ([]dispatch.Candidate, error) {
	active, err := s.dispatcher.ActiveLeases(ctx)
	if err != nil {
		return nil, err
	}
	busyDevices := make(map[string]bool, len(active))
	for _, lease := range active {
		busyDevices[lease.DeviceID] = true
	}
	if s.phone != nil {
		for _, call := range s.phone.Active("") {
			if strings.TrimSpace(call.DeviceID) != "" {
				busyDevices[call.DeviceID] = true
			}
		}
	}
	var usage map[string]int64
	var lastUsed map[string]time.Time
	if rankByUsage {
		usage, err = s.dispatcher.DailyUsageCounts(ctx, "")
		if err != nil {
			return nil, err
		}
		lastUsed, err = s.dispatcher.LastUsedTimes(ctx)
		if err != nil {
			return nil, err
		}
	}
	learned, err := db.GetLearnedSIMPhoneNumberIndex()
	if err != nil {
		return nil, err
	}
	result := make([]dispatch.Candidate, 0)
	for _, pool := range pools {
		for _, member := range pool.Members {
			if member.Profile == nil || member.Card == nil {
				continue
			}
			deviceID := strings.TrimSpace(member.Card.LastDeviceID)
			route, exists := s.routingDevice(ctx, deviceID)
			remote := s.NetworkTerminalDevice(deviceID)
			current := exists && sameICCID(route.ICCID, member.Profile.ICCID)
			detected := learnedProfileNumber(learned, member.Profile.ICCID, member.Profile.IMSI)
			if remote {
				detected = route.ProfileNumbers[db.CanonicalICCID(member.Profile.ICCID)]
				if current {
					detected = route.Number
				}
			}
			if detected != member.Number.E164 || member.Number.E164 == "" {
				continue
			}
			status := strings.ToLower(strings.TrimSpace(member.Number.Status))
			enabled := pool.Enabled && member.Enabled && status != "disabled" && status != "suspended"
			if !current && (member.Card.Type != resourcecatalog.CardContainerTypeEUICC || s.IsCloudSIMVoiceDevice(deviceID)) {
				enabled = false
			}
			busy := busyDevices[deviceID] || route.Busy
			result = append(result, dispatch.Candidate{
				PoolID: pool.ID, DeviceID: deviceID, CardID: member.Card.ID,
				ProfileID: member.Profile.ID, NumberID: member.Number.ID, Priority: member.Priority,
				Online: exists && route.Online && route.VoiceBridge, Enabled: enabled,
				Faulted: route.Faulted, Busy: busy, Switching: route.Switching,
				Registering: route.Registering, AlreadyActive: current, IMSReady: route.VoiceReady,
				DailyUseCount: usage[member.Card.ID],
				LastUsedAt:    lastUsed[member.Number.ID],
				VerifyCatalog: true,
			})
		}
	}
	return result, nil
}

func (s *Server) prepareDispatchLease(parent context.Context, lease dispatch.ResourceLease, member resourcecatalog.NumberPoolMemberView) (preparedLease dispatch.ResourceLease, prepareErr error) {
	ctx, cancel := context.WithTimeout(parent, dispatchPreparationTimeout)
	defer cancel()
	preparedLease = lease
	route, exists := s.routingDevice(ctx, lease.DeviceID)
	if !exists || !route.VoiceBridge || member.Profile == nil {
		return lease, dispatchAttemptError{code: "no_resource", err: errors.New("线路设备已离线")}
	}
	current := sameICCID(route.ICCID, member.Profile.ICCID)
	if !current && s.IsCloudSIMVoiceDevice(lease.DeviceID) {
		return lease, dispatchAttemptError{code: "no_resource", err: errCloudSIMFixedProfile}
	}
	originalICCID := ""
	switched := false
	defer func() {
		if !switched || prepareErr == nil {
			return
		}
		if rollbackErr := s.rollbackDispatchProfile(lease.DeviceID, originalICCID); rollbackErr != nil {
			prepareErr = fmt.Errorf("%w; restore original profile failed: %v", prepareErr, rollbackErr)
		}
	}()
	var err error
	if !current {
		originalICCID = strings.TrimSpace(route.ICCID)
		lease, err = s.dispatcher.Transition(ctx, lease.ID, lease.Version, dispatch.LeaseSwitching)
		if err != nil {
			return lease, dispatchAttemptError{code: "profile_switch_failed", err: err}
		}
		if err = s.switchDispatchProfileAndWait(ctx, lease.DeviceID, member.Profile.ICCID, member.Profile.AID); err != nil {
			rollbackErr := s.rollbackDispatchProfile(lease.DeviceID, originalICCID)
			if rollbackErr != nil {
				err = fmt.Errorf("%w; restore original profile failed: %v", err, rollbackErr)
			}
			return lease, dispatchAttemptError{code: "profile_switch_failed", err: err}
		}
		switched = true
		if auditErr := s.resourceCatalog.RecordAudit(ctx, lease.UserID, "profile.switched", "card", lease.CardID, map[string]any{
			"device_id": lease.DeviceID, "profile_id": lease.ProfileID, "request_id": lease.RequestID,
		}); auditErr != nil {
			logger.Warn("记录 Profile 切换审计失败", "request_id", lease.RequestID, "err", auditErr)
		}
		lease, err = s.dispatcher.Transition(ctx, lease.ID, lease.Version, dispatch.LeaseIdentityRefresh)
		if err != nil {
			return lease, dispatchAttemptError{code: "profile_switch_failed", err: err}
		}
	}
	lease, err = s.dispatcher.Transition(ctx, lease.ID, lease.Version, dispatch.LeaseRegistering)
	if err != nil {
		return lease, dispatchAttemptError{code: "ims_not_ready", err: err}
	}
	if err = s.ensureCallRegistrationReady(ctx, lease.DeviceID); err != nil {
		return lease, dispatchAttemptError{code: "ims_not_ready", err: err}
	}
	lease, err = s.dispatcher.Transition(ctx, lease.ID, lease.Version, dispatch.LeaseReady)
	if err != nil {
		return lease, dispatchAttemptError{code: "ims_not_ready", err: err}
	}
	return lease, nil
}

func (s *Server) switchDispatchProfileAndWait(ctx context.Context, deviceID, iccid, aid string) error {
	if s.IsCloudSIMVoiceDevice(deviceID) {
		return errCloudSIMFixedProfile
	}
	if s != nil && s.dispatchProfileSwitch != nil {
		return s.dispatchProfileSwitch(ctx, deviceID, iccid, aid)
	}
	if s.NetworkTerminalDevice(deviceID) {
		return s.terminalVoicePreparation(ctx, deviceID, terminalVoiceSwitch, iccid, aid)
	}
	return s.pool.SwitchESIMProfileAndWait(ctx, deviceID, iccid, aid)
}

func (s *Server) rollbackDispatchProfile(deviceID, iccid string) error {
	if s != nil && s.dispatchProfileRestore != nil {
		return s.dispatchProfileRestore(deviceID, iccid)
	}
	return s.restoreDispatchProfile(deviceID, iccid)
}

func (s *Server) ensureCallRegistrationReady(ctx context.Context, deviceID string) error {
	if s != nil && s.callRegistrationReady != nil {
		return s.callRegistrationReady(ctx, deviceID)
	}
	if s == nil || s.pool == nil {
		return errors.New("device pool is unavailable")
	}
	if s.IsCloudSIMVoiceDevice(deviceID) {
		return s.waitCloudSIMVoiceReady(ctx, deviceID)
	}
	if s.NetworkTerminalDevice(deviceID) {
		return s.terminalVoicePreparation(ctx, deviceID, terminalVoiceReady, "", "")
	}
	if err := s.pool.PrepareCellularCall(ctx, deviceID); err != nil {
		return err
	}
	if s.pool.IsNativeVoLTE(deviceID) || s.pool.IsModemVoice(deviceID) {
		return nil
	}
	if state, ok := s.pool.GetVoWiFiRuntimeState(deviceID); ok && state.IMSReady {
		return nil
	}
	if !s.pool.IsVoWiFiActive(deviceID) {
		if err := s.pool.EnableVoWiFi(deviceID); err != nil {
			return err
		}
	}
	return s.pool.WaitVoWiFiIMSReady(ctx, deviceID)
}

func (s *Server) restoreDispatchProfile(deviceID, iccid string) error {
	if s.IsCloudSIMVoiceDevice(deviceID) {
		return errCloudSIMFixedProfile
	}
	iccid = strings.TrimSpace(iccid)
	if iccid == "" || s.pool == nil {
		return errors.New("original profile identity is unavailable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if s.NetworkTerminalDevice(deviceID) {
		return s.terminalVoicePreparation(ctx, deviceID, terminalVoiceRestore, iccid, "")
	}
	if err := s.pool.SwitchESIMProfileAndWait(ctx, deviceID, iccid, ""); err != nil {
		return err
	}
	if s.pool.IsNativeVoLTE(deviceID) || s.pool.IsModemVoice(deviceID) {
		return nil
	}
	if !s.pool.IsVoWiFiActive(deviceID) {
		if err := s.pool.EnableVoWiFi(deviceID); err != nil {
			return err
		}
	}
	if err := s.pool.WaitVoWiFiIMSReady(ctx, deviceID); err != nil {
		return err
	}
	logger.Info("调度切卡失败后已恢复原 Profile", "device_id", deviceID)
	return nil
}

func dispatchMember(pool resourcecatalog.NumberPoolView, numberID string) (resourcecatalog.NumberPoolMemberView, bool) {
	for _, member := range pool.Members {
		if member.Number.ID == numberID {
			return member, true
		}
	}
	return resourcecatalog.NumberPoolMemberView{}, false
}

func excludeDispatchCard(candidates []dispatch.Candidate, cardID string) []dispatch.Candidate {
	result := candidates[:0]
	for _, candidate := range candidates {
		if candidate.CardID != cardID {
			result = append(result, candidate)
		}
	}
	return result
}

func excludeDispatchNumber(candidates []dispatch.Candidate, numberID string) []dispatch.Candidate {
	result := candidates[:0]
	for _, candidate := range candidates {
		if candidate.NumberID != numberID {
			result = append(result, candidate)
		}
	}
	return result
}

func sameICCID(left, right string) bool {
	normalize := func(value string) string {
		value = strings.TrimSpace(value)
		return strings.TrimRight(value, "Ff")
	}
	return normalize(left) != "" && normalize(left) == normalize(right)
}

func writeDispatchReserveError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, dispatch.ErrActiveUserLease):
		writeDispatchError(c, http.StatusConflict, "user_busy", "当前账户已有进行中的通话")
	case errors.Is(err, dispatch.ErrNoResource):
		writeDispatchError(c, http.StatusConflict, "no_resource", "当前没有可分配的外呼线路")
	default:
		writeDispatchError(c, http.StatusInternalServerError, "dispatch_unavailable", "线路分配失败")
	}
}

func writeDispatchError(c *gin.Context, status int, code, message string) {
	noteOutboundAttemptFailure(c, code)
	c.JSON(status, gin.H{"status": "error", "code": code, "message": message, "request_id": requestID(c)})
}
