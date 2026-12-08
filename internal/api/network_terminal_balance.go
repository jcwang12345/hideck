package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/yibaiba/hideck/internal/balance"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/terminal"
)

const terminalBalanceTransport = "business.balance"

type terminalBalanceGateway struct {
	center *Server
	local  *balance.PoolGateway
}

type terminalBalanceInput struct {
	Action, ICCID, Destination, Message string
}

type terminalBalanceSnapshot struct {
	balance.DeviceSnapshot
	RouteSMSViaIMS bool
}

func (g terminalBalanceGateway) Snapshot(deviceID string) (balance.DeviceSnapshot, error) {
	if !g.center.NetworkTerminalDevice(deviceID) {
		return g.local.Snapshot(deviceID)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var response terminalBalanceSnapshot
	if err := g.exchange(ctx, deviceID, terminalBalanceInput{Action: "snapshot"}, &response); err != nil {
		return balance.DeviceSnapshot{}, err
	}
	response.DeviceID = deviceID
	response.RouteSMSViaVoWiFi = response.RouteSMSViaIMS
	return response.DeviceSnapshot, nil
}

func (g terminalBalanceGateway) SendVoWiFiSMS(ctx context.Context, s balance.DeviceSnapshot, destination, message string) error {
	if !g.center.NetworkTerminalDevice(s.DeviceID) {
		return g.local.SendVoWiFiSMS(ctx, s, destination, message)
	}
	return g.sendSMS(ctx, s, "ims_sms", destination, message)
}

func (g terminalBalanceGateway) SendBackendSMS(ctx context.Context, s balance.DeviceSnapshot, destination, message string) error {
	if !g.center.NetworkTerminalDevice(s.DeviceID) {
		return g.local.SendBackendSMS(ctx, s, destination, message)
	}
	return g.sendSMS(ctx, s, "backend_sms", destination, message)
}

func (g terminalBalanceGateway) sendSMS(ctx context.Context, s balance.DeviceSnapshot, action, destination, message string) error {
	if err := g.center.pool.CheckSMSWindow(); err != nil {
		return err
	}
	return g.exchange(ctx, s.DeviceID, terminalBalanceInput{
		Action: action, ICCID: s.ICCID, Destination: destination, Message: message,
	}, nil)
}

func (g terminalBalanceGateway) SendVoWiFiUSSD(ctx context.Context, deviceID, code string) (balance.USSDResponse, error) {
	if !g.center.NetworkTerminalDevice(deviceID) {
		return g.local.SendVoWiFiUSSD(ctx, deviceID, code)
	}
	return g.sendUSSD(ctx, deviceID, "ims_ussd", code)
}

func (g terminalBalanceGateway) SendBackendUSSD(ctx context.Context, deviceID, code string) (balance.USSDResponse, error) {
	if !g.center.NetworkTerminalDevice(deviceID) {
		return g.local.SendBackendUSSD(ctx, deviceID, code)
	}
	return g.sendUSSD(ctx, deviceID, "backend_ussd", code)
}

func (g terminalBalanceGateway) sendUSSD(ctx context.Context, deviceID, action, code string) (balance.USSDResponse, error) {
	var result balance.USSDResponse
	d, ok := g.center.terminalDeviceResource(ctx, deviceID)
	if !ok || !d.Online || d.ICCID == "" {
		return result, balance.ErrIdentityMissing
	}
	err := g.exchange(ctx, deviceID, terminalBalanceInput{Action: action, ICCID: d.ICCID, Destination: code}, &result)
	return result, err
}

func (g terminalBalanceGateway) exchange(ctx context.Context, deviceID string, input terminalBalanceInput, result any) error {
	id, local, ok := terminal.ParseDeviceKey(deviceID)
	if !ok {
		return balance.ErrDeviceNotFound
	}
	request, err := json.Marshal(input)
	if err != nil {
		return err
	}
	reply, err := g.center.networkTerminals.Call(ctx, id, terminal.Request{Operation: terminalBalanceTransport, DeviceID: local, Body: request})
	if err != nil {
		return err
	}
	switch reply.Status {
	case http.StatusOK:
		if result != nil {
			return json.Unmarshal(reply.Body, result)
		}
		return nil
	case http.StatusNotFound:
		return balance.ErrDeviceNotFound
	case http.StatusConflict:
		return balance.ErrIdentityMissing
	default:
		return errors.New("远端终端未完成运营商余额请求")
	}
}

func (s *Server) handleTerminalBalance(ctx context.Context, request terminal.Request) terminal.Reply {
	var input terminalBalanceInput
	if len(request.Body) > 4096 || json.Unmarshal(request.Body, &input) != nil || request.DeviceID == "" || s.pool == nil {
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	gateway := balance.NewPoolGateway(s.pool)
	snapshot, err := gateway.Snapshot(request.DeviceID)
	if errors.Is(err, balance.ErrIdentityMissing) {
		return terminal.Reply{Status: http.StatusConflict}
	}
	if err != nil {
		return terminal.Reply{Status: http.StatusNotFound}
	}
	if input.Action == "snapshot" {
		response, _ := json.Marshal(terminalBalanceSnapshot{DeviceSnapshot: snapshot, RouteSMSViaIMS: snapshot.RouteSMSViaVoWiFi})
		return terminal.Reply{Status: http.StatusOK, Body: response}
	}
	if !sameICCID(input.ICCID, snapshot.ICCID) || s.pool.IsESIMSwitching(request.DeviceID) {
		return terminal.Reply{Status: http.StatusConflict}
	}
	var result balance.USSDResponse
	switch input.Action {
	case "ims_sms":
		err = gateway.SendVoWiFiSMS(ctx, snapshot, input.Destination, input.Message)
	case "backend_sms":
		err = gateway.SendBackendSMS(ctx, snapshot, input.Destination, input.Message)
	case "ims_ussd":
		result, err = gateway.SendVoWiFiUSSD(ctx, request.DeviceID, input.Destination)
	case "backend_ussd":
		result, err = gateway.SendBackendUSSD(ctx, request.DeviceID, input.Destination)
	default:
		return terminal.Reply{Status: http.StatusBadRequest}
	}
	if err != nil {
		return terminal.Reply{Status: http.StatusBadGateway}
	}
	response, _ := json.Marshal(result)
	return terminal.Reply{Status: http.StatusOK, Body: response}
}

func (s *Server) matchTerminalBalanceSMS(ctx context.Context, terminalID string, rows []db.SMS) {
	if s.balance == nil || len(rows) == 0 {
		return
	}
	devices := s.terminalResources.read(ctx, terminalID)
	for _, row := range rows {
		if time.Since(row.Timestamp) > balance.DefaultQueryTimeout || strings.TrimSpace(row.Sender) == "" {
			continue
		}
		for id, device := range devices {
			if sameICCID(row.ICCID, device.ICCID) {
				_, _ = s.balance.HandleInboundSMS(ctx, balance.InboundSMS{
					DeviceID: id, ICCID: row.ICCID, Sender: row.Sender, Content: row.Content, Time: row.Timestamp,
				})
				break
			}
		}
	}
}
