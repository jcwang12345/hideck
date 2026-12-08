package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/automation"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/terminal"
)

const terminalAutomationRun = "business.automatic.run"

type terminalAutomationResult struct {
	Output string
	Error  string
}

func (e *automaticTaskExecutor) executeRemote(ctx context.Context, task automation.Task, progress func(string) error, job *db.MarketingSMSJob) (output string, executeErr error) {
	s := e.server
	node, local, ok := terminal.ParseDeviceKey(task.DeviceID)
	if !ok {
		return "", automation.Permanent(terminal.ErrOffline)
	}
	gen := s.networkTerminals.ConnectionGeneration(node)
	d, ok := s.terminalDeviceResource(ctx, task.DeviceID)
	if gen == 0 || !ok || !d.Online || !d.VoiceBridge {
		return "", terminal.ErrOffline
	}
	if d.Busy || d.Switching || !s.uniqueNetworkTerminalSIM(ctx, task.DeviceID, d.ICCID) {
		return "", errors.New("远端设备忙或 SIM 正在变更")
	}
	if err := reportAutomationProgress(progress, "正在通过插卡终端执行任务"); err != nil {
		return "", err
	}

	var managed *managedOutboundLease
	callID := ""
	if task.TaskType == automation.TaskTypeCall {
		var err error
		managed, err = s.reserveDirectOutbound(ctx, fmt.Sprintf("automatic-task:%d", task.ID), task.DeviceID, task.ProfileICCID, "", task.Payload.Phone)
		if err != nil {
			return "", automation.Permanent(err)
		}
		defer func() {
			if !managed.finished {
				s.releaseManagedOutbound(context.Background(), managed, "automatic_task_failed", executeErr)
			}
		}()
		destination, err := s.managedOutboundDestination(ctx, managed)
		if err != nil {
			return "", automation.Permanent(err)
		}
		task.Payload.Phone = destination
		if err := s.pool.AuthorizeTerminalCall(ctx, destination, task.ProfileICCID, managed.Resource.Number.E164); err != nil {
			return "", automation.Permanent(err)
		}
		if err := s.transitionManagedOutbound(ctx, managed, dispatch.LeaseRegistering); err != nil {
			return "", automation.Permanent(err)
		}
		if err := s.transitionManagedOutbound(ctx, managed, dispatch.LeaseReady); err != nil {
			return "", automation.Permanent(err)
		}
		callID = "automatic-" + uuid.NewString()
		if err := s.bindManagedOutbound(ctx, managed, callID); err != nil {
			return "", automation.Permanent(err)
		}
	} else {
		if task.TaskType == automation.TaskTypeSMS {
			if err := s.pool.CheckSMSWindow(); err != nil {
				return "", automation.Permanent(err)
			}
		}
		lease, err := s.dispatcher.ReserveMaintenance(ctx, dispatch.MaintenanceInput{
			UserID: fmt.Sprintf("automatic-task:%d", task.ID), Operation: "automatic_task", DeviceID: task.DeviceID,
			CardID: "automatic-device:" + task.DeviceID, ProfileID: "automatic-profile:" + task.ProfileICCID,
		})
		if err != nil {
			return "", err
		}
		defer func() { s.releaseSMSSendLease(lease.Lease.ID, executeErr) }()
	}

	task.DeviceID = local
	request, err := json.Marshal(task)
	if err != nil {
		return "", automation.Permanent(err)
	}
	if job != nil {
		if err := checkMarketingSMSJob(ctx, job, task.ProfileICCID); err != nil {
			return "", err
		}
	}
	reply, err := s.networkTerminals.CallGeneration(ctx, node, gen, terminal.Request{
		Operation: terminalAutomationRun, DeviceID: local, Body: request,
	})
	var result terminalAutomationResult
	if err == nil && (reply.Status != http.StatusOK || json.Unmarshal(reply.Body, &result) != nil) {
		err = errors.New("终端未返回有效的任务结果")
	}
	if err == nil && result.Error != "" {
		err = errors.New(result.Error)
	}
	if managed != nil {
		kind, reason := dispatch.OutcomeCompleted, ""
		if err != nil {
			kind, reason = dispatch.OutcomeUnknownFailed, err.Error()
		}
		finishCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = errors.Join(err, s.completeManagedOutbound(finishCtx, managed, callID, kind, reason))
	}
	if err != nil {
		// A timeout or lost reply can occur after a call or send was submitted.
		return result.Output, automation.Permanent(err)
	}
	return result.Output, nil
}

func (s *Server) handleTerminalAutomation(ctx context.Context, request terminal.Request) terminal.Reply {
	var task automation.Task
	if len(request.Body) > maxTerminalBody || json.Unmarshal(request.Body, &task) != nil || task.DeviceID == "" || task.DeviceID != request.DeviceID {
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	if err := validateAutomaticTaskDevice(task); err != nil {
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	if _, err := automation.NormalizeTask(task, time.Now()); err != nil {
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	output, err := (&automaticTaskExecutor{server: s}).executeLocal(ctx, task, func(string) error { return ctx.Err() }, true, nil)
	result := terminalAutomationResult{Output: output}
	if err != nil {
		result.Error = "远端终端任务执行失败"
	}
	body, _ := json.Marshal(result)
	return terminal.Reply{Status: http.StatusOK, Body: body}
}

func (e *automaticTaskExecutor) executeTerminalCall(ctx context.Context, task automation.Task) (string, error) {
	result, err := e.server.simulateCall(ctx, task.DeviceID, voicehost.SimulateCallRequest{
		Callee: task.Payload.Phone, HoldSeconds: task.Payload.HoldSeconds,
	})
	if err != nil {
		return "", err
	}
	if result == nil || !result.Success {
		return "", errors.New("远端 VoWiFi 通话未成功")
	}
	return fmt.Sprintf("VoWiFi 通话已完成，duration_ms=%d", result.DurationMs), nil
}

func (s *Server) terminalTimedCall(ctx context.Context, deviceID, iccid string, req voicehost.SimulateCallRequest) (*voicehost.SimulateCallResult, error) {
	id, local, ok := terminal.ParseDeviceKey(deviceID)
	if !ok {
		return nil, terminal.ErrOffline
	}
	gen := s.networkTerminals.ConnectionGeneration(id)
	if gen == 0 {
		return nil, terminal.ErrOffline
	}
	d, ok := s.terminalDeviceResource(ctx, deviceID)
	if !ok || !d.Online || !d.VoiceBridge || !sameICCID(d.ICCID, iccid) || !s.uniqueNetworkTerminalSIM(ctx, deviceID, iccid) {
		return nil, errors.New("所选远端 SIM 已变更")
	}
	if !d.VoiceReady || d.Runtime == nil || d.Runtime.ProxyID == "" {
		return nil, errors.New("所选远端 SIM 没有通过代理注册的通话线路")
	}
	if err := s.pool.AuthorizeTerminalCall(ctx, req.Callee, iccid, d.Number); err != nil {
		return nil, err
	}
	req.CaptureBasePath = ""
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	reply, err := s.networkTerminals.CallGeneration(ctx, id, gen, terminal.Request{
		Operation: terminalVoiceTimedCall, DeviceID: local, Body: body, Params: map[string]string{"iccid": iccid},
	})
	if err != nil {
		return nil, err
	}
	var result voicehost.SimulateCallResult
	if reply.Status != http.StatusOK || json.Unmarshal(reply.Body, &result) != nil {
		return nil, errors.New("插卡终端未能完成 VoWiFi 外呼")
	}
	return &result, nil
}

const terminalVoiceTimedCall = "business.voice.timed"

func (s *Server) handleTerminalTimedCall(ctx context.Context, request terminal.Request) terminal.Reply {
	var req voicehost.SimulateCallRequest
	if len(request.Body) > maxTerminalBody || json.Unmarshal(request.Body, &req) != nil || strings.TrimSpace(req.Callee) == "" {
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	worker := s.pool.GetWorker(request.DeviceID)
	if worker == nil || !sameICCID(worker.CurrentICCID(), request.Params["iccid"]) {
		return terminal.Reply{Status: http.StatusConflict}
	}
	req.CaptureBasePath = ""
	result, err := s.simulateCall(ctx, request.DeviceID, req)
	if err != nil || result == nil {
		return terminal.Reply{Status: http.StatusBadGateway}
	}
	result.AudioPath, result.PCAPPath, result.SourceAudioPath = "", "", ""
	body, _ := json.Marshal(result)
	return terminal.Reply{Status: http.StatusOK, Body: body}
}
