package device

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yibaiba/hideck/internal/config"
)

// 锁住现状:扫描到的硬件复用了某 IMEI 配置的旧路径,但实时 IMEI 与配置不符 → 不得绑定。
func TestRescanCharacterization_MismatchedIMEIOnReusedPathDoesNotBind(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	raw := "devices:\n- id: dev1\n  device_backend: qmi\n  modem_imei: \"111111111111111\"\n  control_device: /dev/cdc-wdm0\n  interface: wwan0\n"
	if err := os.WriteFile(configPath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	if err := config.InitGlobalManager(configPath); err != nil {
		t.Fatalf("InitGlobalManager() error = %v", err)
	}

	origDiscover := discoverQMIDevicesFn
	discoverQMIDevicesFn = func() ([]QMIDevice, error) {
		return []QMIDevice{{ControlPath: "/dev/cdc-wdm0", NetInterface: "wwan0", USBPath: "/sys/bus/usb/devices/1-2"}}, nil
	}
	t.Cleanup(func() { discoverQMIDevicesFn = origDiscover })

	origResolve := resolveDiscoveredQMIDeviceFn
	resolveDiscoveredQMIDeviceFn = func(dev QMIDevice, timeout time.Duration, allowIMEIProbe bool) (QMIDevice, string) {
		// 返回一个不同的 IMEI
		return dev, "222222222222222"
	}
	t.Cleanup(func() { resolveDiscoveredQMIDeviceFn = origResolve })

	p := NewPool(&config.Config{})
	defer p.cancel()

	err := p.RescanAndReconnect()
	if err != nil {
		t.Fatalf("RescanAndReconnect failed: %v", err)
	}

	w := p.GetWorker("dev1")
	if w != nil {
		t.Fatalf("Expected no worker to be bound due to mismatched IMEI on reused path, got worker: %+v", w.Config)
	}
}

func TestRescanClearsStaleStagesAfterModemUnplugged(t *testing.T) {
	for _, phase := range []LifecyclePhase{LifecyclePhaseUSBWait, LifecyclePhaseWorkerStarting} {
		t.Run(string(phase), func(t *testing.T) {
			usbPath := filepath.Join(t.TempDir(), "1-4.2")
			if err := os.Mkdir(usbPath, 0o700); err != nil {
				t.Fatal(err)
			}
			cfg := config.DeviceConfig{ID: "dev1", DeviceBackend: "qmi", ModemIMEI: "111111111111111"}
			pool := NewPool(&config.Config{Devices: []config.DeviceConfig{cfg}})
			defer pool.cancel()
			attached := cfg
			attached.USBPath = usbPath
			pool.rememberRuntimeQMIAttachment(attached)
			pool.lifecycle.BeginRecovery(cfg.ID, phase, "fixture", time.Minute)
			rescan := func() {
				pool.reconcileOfflineRescanDevice(rescanReconnectOptions{}, cfg, nil, nil, []config.DeviceConfig{cfg})
			}
			rescan()
			if snap := pool.LifecycleSnapshot(cfg.ID); snap.Phase != phase {
				t.Fatalf("still enumerating: phase = %q, want %q", snap.Phase, phase)
			}
			if err := os.Remove(usbPath); err != nil {
				t.Fatal(err)
			}
			pool.modemRebootRecovering[cfg.ID] = true
			rescan()
			if snap := pool.LifecycleSnapshot(cfg.ID); snap.Phase != phase {
				t.Fatalf("active reboot: phase = %q, want %q", snap.Phase, phase)
			}
			delete(pool.modemRebootRecovering, cfg.ID)
			if phase == LifecyclePhaseUSBWait {
				pool.AttachWorkerForTest(&Worker{ID: cfg.ID, Config: attached})
			}
			rescan()
			if worker := pool.GetWorker(cfg.ID); worker != nil {
				t.Fatal("unplugged device still has a worker")
			}
			if snap := pool.LifecycleSnapshot(cfg.ID); snap.Phase != LifecyclePhaseOffline || snap.Recovering {
				t.Fatalf("confirmed USB removal: got %+v", snap)
			}
		})
	}
}

func TestRescanStartupFailureAfterUnplugDoesNotLeaveStarting(t *testing.T) {
	pool := NewPool(&config.Config{})
	defer pool.cancel()
	cfg := config.DeviceConfig{
		ID: "dev1", DeviceBackend: "at",
		USBPath: filepath.Join(t.TempDir(), "1-4.2"), ControlDevice: filepath.Join(t.TempDir(), "control"),
	}
	pool.startRescanWorker(rescanWorkerStart{config: cfg, lifecycleReason: "fixture"})
	if snap := pool.LifecycleSnapshot(cfg.ID); snap.Phase != LifecyclePhaseOffline || snap.Recovering {
		t.Fatalf("unplugged modem is shown as starting: %+v", snap)
	}
}
