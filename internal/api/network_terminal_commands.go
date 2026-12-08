package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/iniwex5/vowifi-go/runtimehost/voicehost"
	"github.com/yibaiba/hideck/internal/automation"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/notify"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/smscodec"
)

const terminalRotateOperation = "business.device.rotate"

func (s *Server) runTerminalCommand(definition notify.CommandDefinition, output notify.CommandContext, args []string) (string, bool) {
	if definition.Name == "list" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		devices := s.cachedDeviceResources(ctx)
		var remote []string
		for id, d := range devices {
			line := id + "  " + d.name
			if s.NetworkTerminalDevice(id) {
				remote = append(remote, line)

			}
		}
		if len(remote) == 0 {
			return "", false
		}
		sort.Strings(remote)
		return "远端插卡终端\n" + strings.Join(remote, "\n"), true
	}
	if !definition.DeviceArgument || len(args) == 0 || !s.NetworkTerminalDevice(args[0]) || definition.Name == "balance" {
		return "", false
	}
	if definition.Dangerous && !output.Confirm("确认在所选插卡终端上执行 /"+definition.Name+"？") {
		if definition.Async {
			output.Reply("操作已取消")
		}
		return "操作已取消", true
	}
	run := func() string {
		ctx, cancel := context.WithTimeout(context.Background(), terminal.MaxOperationTimeout)
		defer cancel()
		message, err := s.runTerminalDeviceCommand(ctx, definition.Name, args)
		if err != nil {
			return "远端设备操作 / 失败\n" + err.Error()
		}
		return message
	}
	if definition.Async {
		go func() { output.Reply(run()) }()
		return "远端设备操作 / 已受理", true
	}
	return run(), true
}

func (s *Server) runTerminalDeviceCommand(ctx context.Context, operation string, args []string) (string, error) {
	deviceID := args[0]
	node, local, _ := terminal.ParseDeviceKey(deviceID)
	d, ok := s.terminalDeviceResource(ctx, deviceID)
	if !ok || !d.Online {
		return "", terminal.ErrOffline
	}
	switch operation {
	case "status":
		return fmt.Sprintf("设备 %s / %s\n运营商 %s\nVoWiFi 语音就绪 %t\n号码 %s", node, d.Name, d.Operator, d.VoiceReady, d.Number), nil
	case "sms":
		contacts, err := db.GetSMSContactsByICCID(d.ICCID, 8, nil, "")
		if err != nil {
			return "", err
		}
		lines := []string{"最近短信"}
		for _, sender := range contacts {
			lines = append(lines, sender.Peer+"  "+sender.LastContent)
		}
		return strings.Join(lines, "\n"), nil
	case "send":
		if len(args) < 3 {
			return "", errors.New("用法 /send [设备] [号码] [短信]")
		}
		if db.MarketingSMSPhone(args[1]) != "" {
			return "", errors.New("请从短信中心发送美国号码短信，以核验用途和授权")
		}
		selection := smsSendSelection{remoteID: deviceID, expectedICCID: d.ICCID, expectedIMSI: d.IMSI}
		access := smsRequestAccess{principal: identity.Principal{UserID: "command-center", Role: identity.RoleAdmin}}
		lease, conflict := s.reserveSMSSend(ctx, access, selection)
		if conflict != nil {
			return "", conflict
		}
		result, err := s.sendTerminalSMS(ctx, selection, args[1], strings.Join(args[2:], " "), smscodec.SubmitOptions{})
		s.releaseSMSSendLease(lease, err)
		if result.SubmissionUnknown {
			return "", errors.New("短信提交结果未知，请勿重复发送")
		}
		if err != nil {
			return "", err
		}
		if result.Status != 2 {
			return "", errors.New("远端线路提交短信失败")
		}
		return "短信已提交", nil
	case "esim":
		return s.terminalCommandProfile(ctx, d, operation, args[1:])
	case "switch":
		release, err := s.reserveTerminalCommandMutation(ctx, d, operation)
		if err != nil {
			return "", err
		}
		defer release()
		return s.terminalCommandProfile(ctx, d, operation, args[1:])
	case "rotate":
		release, err := s.reserveTerminalCommandMutation(ctx, d, operation)
		if err != nil {
			return "", err
		}
		defer release()
		reply, err := s.networkTerminals.Call(ctx, node, terminal.Request{Operation: terminalRotateOperation, DeviceID: local})
		if err != nil {
			return "", err
		}
		var result string
		if reply.Status != http.StatusOK || json.Unmarshal(reply.Body, &result) != nil {
			return "", errors.New("远端设备切换公网 IP 失败")
		}
		return result, nil
	case "vocall", "cellcall":
		return s.terminalCommandCall(ctx, d, operation, args[1:])
	default:
		return "", errors.New("此命令尚未支持远端终端")
	}
}

func (s *Server) terminalCommandProfile(ctx context.Context, device terminalDeviceResource, operation string, args []string) (string, error) {
	var profiles []resourcecatalog.ProfileObservation
	lines := []string{"eSIM 档案"}
	for _, card := range device.Cards {
		if card.EID == "" {
			continue
		}
		for _, profile := range card.Profiles {
			profiles = append(profiles, profile)
			lines = append(lines, fmt.Sprintf("%d  %s  %s", len(profiles), profile.Name, profile.ICCID))
		}
	}
	if operation == "esim" {
		return strings.Join(lines, "\n"), nil
	}
	if len(args) != 1 || device.Busy || device.Switching {
		return "", errors.New("用法 /switch [设备] [序号或 ICCID]，设备须空闲")
	}
	for index, profile := range profiles {
		if sameICCID(profile.ICCID, args[0]) || strconv.Itoa(index+1) == args[0] {
			if err := s.switchDispatchProfileAndWait(ctx, device.ID, profile.ICCID, profile.AID); err != nil {
				return "", err
			}
			return "eSIM 档案已切换", nil
		}
	}
	return "", errors.New("未找到对应 eSIM 档案")
}

func (s *Server) terminalCommandCall(ctx context.Context, d terminalDeviceResource, mode string, args []string) (string, error) {
	if len(args) < 1 || len(args) > 2 {
		return "", errors.New("请输入被叫号码和可选的保持秒数")
	}
	req := deviceVoWiFiCallRequest{Callee: args[0]}
	if len(args) == 2 {
		seconds, err := strconv.Atoi(args[1])
		if err != nil || seconds <= 0 {
			return "", errors.New("保持秒数需要正整数")
		}
		req.HoldSeconds = min(seconds, voicehost.MaxSimulateCallHoldSeconds)
	}
	seconds, message := validateVoWiFiCallRequest(d.ID, req)
	if message != "" {
		return "", errors.New(message)
	}
	if mode == "cellcall" {
		task := automation.Task{Name: "命令中心蜂窝呼叫", DeviceID: d.ID, ProfileICCID: d.ICCID,
			TaskType: automation.TaskTypeCall, Environment: automation.EnvironmentCellular, IntervalDays: 1,
			StartDate: time.Now().Format("2006-01-02"), RunTime: "00:00", Timezone: "Asia/Shanghai",
			Payload: automation.Payload{Phone: req.Callee, HoldSeconds: seconds}}
		return (&automaticTaskExecutor{server: s}).executeRemote(ctx, task, nil, nil)
	}
	result, err := s.RunManagedSimulatedCall(ctx, notify.ManagedCallRequest{ActorID: "command-center",
		DeviceID: d.ID, ICCID: d.ICCID, Callee: req.Callee, HoldSeconds: seconds})
	if err != nil {
		return "", err
	}
	if result.Voice == nil || !result.Voice.Success {
		return "", errors.New("远端 VoWiFi 通话未成功")
	}
	return fmt.Sprintf("VoWiFi 通话完成，持续 %.1f 秒", float64(result.Voice.DurationMs)/1000), nil
}

func (s *Server) handleTerminalRotate(ctx context.Context, request terminal.Request) terminal.Reply {
	worker := s.pool.GetWorker(request.DeviceID)
	if worker == nil || ctx.Err() != nil {
		return terminal.Reply{Status: http.StatusNotFound}
	}
	old, next, err := worker.Rotate()
	if err != nil {
		return terminal.Reply{Status: http.StatusBadGateway}
	}
	body, _ := json.Marshal(fmt.Sprintf("远端设备出口更新完成\n旧 IP %s\n新 IP %s", old, next))
	return terminal.Reply{Status: http.StatusOK, Body: body}
}

func (s *Server) reserveTerminalCommandMutation(ctx context.Context, d terminalDeviceResource, operation string) (func(), error) {
	busy, err := s.smsDeviceBusy(ctx, d.ID, "")
	if err != nil {
		return nil, err
	}
	if busy {
		return nil, errors.New("远端设备正在执行线路操作")
	}
	leased, err := s.dispatcher.ReserveMaintenance(ctx, dispatch.MaintenanceInput{
		UserID: "command-center", Operation: operation, DeviceID: d.ID,
		CardID: "diagnostic-device:" + d.ID, ProfileID: "diagnostic-profile:" + d.ID,
	})
	if err != nil {
		return nil, err
	}
	return func() { s.releaseSMSSendLease(leased.Lease.ID, nil) }, nil
}
