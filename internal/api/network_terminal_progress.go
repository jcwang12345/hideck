package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/terminal"
)

const terminalESIMDownload = "business.esim.download"
const terminalOperatorScan = "business.operator.scan"

func (s *Server) forwardTerminalProgress(c *gin.Context, terminalID, localID, operation string) {
	c.Abort()
	query := c.Request.URL.Query()
	query.Del("terminal_id")
	// The stream handlers hold an established HTTP connection while hardware
	// responds, including periods with no progress events.
	controller := http.NewResponseController(c.Writer)
	_ = controller.SetWriteDeadline(time.Time{})
	emit := func(data json.RawMessage) {
		businessStreamHeaders(c)
		if operation == terminalOperatorScan {
			c.SSEvent("operator_scan", data)
			c.Writer.Flush()
			return
		}
		businessProgress(c, string(data))
	}
	fail := func(message string) {
		fields := gin.H{"step": "error", "msg": message, "pct": -1}
		if operation == terminalOperatorScan {
			fields = gin.H{"status": "failed", "retryable": false, "message": message}
		}
		body, _ := json.Marshal(fields)
		emit(body)
	}
	reply, err := s.networkTerminals.CallProgress(c.Request.Context(), terminalID,
		terminal.Request{Operation: operation, DeviceID: localID, Query: query.Encode()}, func(data json.RawMessage) {
			if json.Valid(data) {
				emit(data)
			}
		})
	if err != nil {
		if !c.Writer.Written() {
			if errors.Is(err, terminal.ErrOffline) {
				c.JSON(http.StatusServiceUnavailable, gin.H{"message": "插卡终端不在线"})
				return
			}
		}
		fail("与插卡终端通信中断，请先刷新设备状态")
		return
	}
	if !json.Valid(reply.Body) || reply.Status < 200 || reply.Status > 599 {
		fail("插卡终端未返回有效结果")
		return
	}
	var event struct {
		Step string `json:"step"`
	}
	_ = json.Unmarshal(reply.Body, &event)
	if operation == terminalESIMDownload && event.Step == "" && !c.Writer.Written() && reply.Status != http.StatusOK {
		c.Data(reply.Status, "application/json; charset=utf-8", reply.Body)
		return
	}
	emit(reply.Body)
}

func (s *Server) terminalProgress(ctx context.Context, request terminal.Request) terminal.Reply {
	if !request.Progress || request.DeviceID == "" || len(request.Query) > maxTerminalBody || len(request.Body) != 0 {
		return terminal.Reply{Status: http.StatusBadRequest, Body: []byte(`{"message":"无效的终端操作请求"}`)}
	}
	values, err := url.ParseQuery(request.Query)
	if err != nil {
		return terminal.Reply{Status: http.StatusBadRequest, Body: []byte(`{"message":"无效的终端操作参数"}`)}
	}
	args := make(map[string]json.RawMessage, len(values)+1)
	for name := range values {
		args[name], _ = json.Marshal(values.Get(name))
	}
	args["device_id"], _ = json.Marshal(request.DeviceID)
	opCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	call := &businessCall{
		ctx: opCtx, cancel: cancel, arguments: args, headers: make(http.Header),
		progress: func(msg string, pct float64) error {
			body, _ := json.Marshal(gin.H{"msg": msg, "pct": pct, "step": "progress"})
			return terminal.SendProgress(opCtx, body)
		},
	}
	switch request.Operation {
	case terminalESIMDownload:
		s.useEsimDownloadProfile(call)
	case terminalOperatorScan:
		return s.terminalOperatorScan(ctx, request.DeviceID)
	}
	if call.status < 200 || call.status > 599 {
		call.JSON(http.StatusInternalServerError, gin.H{"step": "error", "msg": "远端终端未完成操作", "pct": -1})
	}
	body, err := json.Marshal(call.result)
	if err != nil || len(body) > maxTerminalBody {
		body, _ = json.Marshal(gin.H{"message": "远端终端结果过大或格式错误"})
		return terminal.Reply{Status: http.StatusBadGateway, Body: body}
	}
	return terminal.Reply{Status: call.status, Body: body}
}

func (s *Server) terminalOperatorScan(ctx context.Context, deviceID string) terminal.Reply {
	worker := s.pool.GetWorker(deviceID)
	if worker == nil {
		return terminalOperatorScanError("设备未找到或已离线")
	}
	if err := validateOperatorScanWorker(worker); err != nil {
		return terminalOperatorScanError(err.Error())
	}
	result := worker.StartOrGetOperatorScan(ctx)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		_, body := operatorScanHTTPStatusAndBody(result)
		data, _ := json.Marshal(body)
		if !operatorScanSSEShouldContinue(result) {
			return terminal.Reply{Status: http.StatusOK, Body: data}
		}
		if err := terminal.SendProgress(ctx, data); err != nil {
			return terminalOperatorScanError("终端连接已中断")
		}
		select {
		case <-ctx.Done():
			return terminalOperatorScanError("扫描响应超时，请刷新设备状态")
		case <-ticker.C:
			result = worker.GetOperatorScanSnapshot()
		}
	}
}

func terminalOperatorScanError(message string) terminal.Reply {
	data, _ := json.Marshal(gin.H{"status": "failed", "retryable": false, "message": message})
	return terminal.Reply{Status: http.StatusOK, Body: data}
}
