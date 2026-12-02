package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/yibaiba/hideck/internal/config"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/outbound"

	"github.com/gin-gonic/gin"
)

type settingsMapperStub struct {
	enabled     bool
	validateErr error
}

func (s *settingsMapperStub) Enabled() bool     { return s.enabled }
func (s *settingsMapperStub) SetEnabled(v bool) { s.enabled = v }
func (s *settingsMapperStub) Validate() error   { return s.validateErr }
func (s *settingsMapperStub) Add(context.Context, string, string) error {
	return nil
}
func (s *settingsMapperStub) Remove(context.Context, string) error { return nil }

func TestSystemSettingsHandlerPersistsAndAppliesOpenWRTMapping(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := writeSystemSettingsFixture(path); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	mapper := &settingsMapperStub{}
	pool := device.NewPoolWithDynamicInterfaceMapper(&config.Config{}, mapper)
	autoAnswer := config.AutoAnswerConfig{
		AudioFile: "greeting.wav",
		Devices:   map[string]config.AutoAnswerDeviceConfig{"wwan0": {Enabled: true, DelaySeconds: 45}},
	}
	server := &Server{
		pool: pool, fullCfg: &config.Config{System: config.SystemConfig{AutoAnswer: autoAnswer}}, configPath: path,
	}

	response := updateSystemSettings(t, server, true)
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !mapper.enabled || !loaded.System.OpenWRTDynamicInterfaces || !server.fullCfg.System.OpenWRTDynamicInterfaces {
		t.Fatalf("mapper=%v loaded=%v runtime=%v", mapper.enabled, loaded.System, server.fullCfg.System)
	}
	if !reflect.DeepEqual(loaded.System.AutoAnswer, autoAnswer) || !reflect.DeepEqual(server.fullCfg.System.AutoAnswer, autoAnswer) {
		t.Fatalf("auto answer was overwritten: persisted=%+v runtime=%+v want=%+v", loaded.System.AutoAnswer, server.fullCfg.System.AutoAnswer, autoAnswer)
	}
}

func TestSystemSettingsHandlerRejectsUnsupportedSystemWithoutPersisting(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := writeSystemSettingsFixture(path); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	mapper := &settingsMapperStub{validateErr: errors.New("当前系统不是 OpenWrt")}
	pool := device.NewPoolWithDynamicInterfaceMapper(&config.Config{}, mapper)
	server := &Server{pool: pool, fullCfg: &config.Config{}, configPath: path}

	response := updateSystemSettings(t, server, true)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if mapper.enabled || loaded.System.OpenWRTDynamicInterfaces {
		t.Fatalf("unsupported setting was applied: mapper=%v config=%v", mapper.enabled, loaded.System)
	}
}

func TestSystemSettingsHandlerRollsBackRuntimeWhenPersistenceFails(t *testing.T) {
	mapper := &settingsMapperStub{}
	pool := device.NewPoolWithDynamicInterfaceMapper(&config.Config{}, mapper)
	server := &Server{
		pool:       pool,
		fullCfg:    &config.Config{},
		configPath: filepath.Join(t.TempDir(), "missing", "config.yaml"),
	}

	response := updateSystemSettings(t, server, true)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%s", response.Code, response.Body.String())
	}
	if mapper.enabled {
		t.Fatal("runtime setting was not rolled back")
	}
}

func TestOutboundCallLimitSettingsPersistAndApply(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte("outbound_limits:\n  call_number_daily:\n    per_day: 30\n    timezone: UTC\n  sms_quiet_hours:\n    timezone: America/New_York\n    start_hour: 8\n    end_hour: 21\nsystem:\n  openwrt_dynamic_interfaces: true\n")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := outbound.New(unusedUsageStore{}, loaded.OutboundLimits, nil)
	if err != nil {
		t.Fatal(err)
	}
	pool := device.NewPool(&config.Config{})
	pool.SetOutboundLimiter(limiter)
	server := &Server{pool: pool, configPath: path}
	router := gin.New()
	router.GET("/limit", server.handleGetOutboundCallLimit)
	router.PUT("/limit", server.handleUpdateOutboundCallLimit)
	check := func(method, body string, wantStatus, wantLimit int) {
		t.Helper()
		request := httptest.NewRequest(method, "/limit", bytes.NewBufferString(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != wantStatus {
			t.Fatalf("response = %d %s, want %d", response.Code, response.Body, wantStatus)
		}
		if wantStatus == http.StatusOK {
			var limit outboundCallLimitSettings
			if err := json.Unmarshal(response.Body.Bytes(), &limit); err != nil {
				t.Fatal(err)
			}
			if limit.PerDay != wantLimit || limit.Timezone != "UTC" {
				t.Fatalf("response = %+v, want %d UTC", limit, wantLimit)
			}
		}
	}
	check(http.MethodGet, "", 200, 30)
	check(http.MethodPut, `{"per_day":100}`, 200, 100)
	check(http.MethodGet, "", 200, 100)
	check(http.MethodPut, `{"per_day":0}`, 400, 0)
	check(http.MethodPut, `{"per_day":1.5}`, 400, 0)
	check(http.MethodPut, `{"per_day":100001}`, 400, 0)
	server.configPath = filepath.Join(t.TempDir(), "missing.yaml")
	check(http.MethodPut, `{"per_day":10}`, 500, 0)
	check(http.MethodGet, "", 200, 100)

	persisted, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if persisted.OutboundLimits.CallNumberDaily == nil || persisted.OutboundLimits.CallNumberDaily.PerDay != 100 ||
		persisted.OutboundLimits.CallNumberDaily.Zone != "UTC" ||
		!reflect.DeepEqual(persisted.OutboundLimits.SMSQuietHours, loaded.OutboundLimits.SMSQuietHours) ||
		!persisted.System.OpenWRTDynamicInterfaces {
		t.Fatalf("unexpected persisted settings: %+v", persisted.OutboundLimits)
	}
}

type unusedUsageStore struct{}

func (unusedUsageStore) Update(context.Context, outbound.Key, func([]outbound.Event) ([]outbound.Event, error)) error {
	panic("settings API must not modify usage")
}

func updateSystemSettings(t *testing.T, server *Server, enabled bool) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(systemSettingsPayload{OpenWRTDynamicInterfaces: enabled})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPut, "/api/settings/system", bytes.NewReader(body))
	ctx.Request.Header.Set("Content-Type", "application/json")
	server.handleUpdateSystemSettings(ctx)
	return recorder
}

func writeSystemSettingsFixture(path string) error {
	data := []byte("system:\n  openwrt_dynamic_interfaces: false\n  auto_answer:\n    audio_file: greeting.wav\n    devices:\n      wwan0:\n        enabled: true\n        delay_seconds: 45\ndevices: []\n")
	return os.WriteFile(path, data, 0o600)
}
