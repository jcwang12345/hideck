package device

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/yibaiba/hideck/internal/config"
)

func TestTerminalSIMQMIStartupQueuesOnlyReservedQMIWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		devices := []config.DeviceConfig{
			{ID: "cloud-first", DeviceBackend: "qmi"},
			{ID: "local-qmi", DeviceBackend: "qmi"},
			{ID: "cloud-at", DeviceBackend: "at"},
			{ID: "cloud-second", DeviceBackend: "qmi"},
			{ID: "cloud-third", DeviceBackend: "qmi"},
		}
		p := NewPool(&config.Config{Devices: devices})
		defer p.cancel()
		require.NoError(t, p.ReserveTerminalSIMDevices([]string{"cloud-first", "cloud-second", "cloud-third", "cloud-at"}))
		started := make(chan string, len(devices))
		firstDone := make(chan struct{})
		p.startConfiguredDevices(devices, func(cfg config.DeviceConfig, _ string) {
			started <- cfg.ID
			if cfg.ID == "cloud-first" {
				select {
				case <-firstDone:
				case <-p.ctx.Done():
				}
			}
		})

		synctest.Wait()
		require.Len(t, started, 3)
		require.ElementsMatch(t, []string{"cloud-first", "local-qmi", "cloud-at"}, []string{<-started, <-started, <-started})
		time.Sleep(2 * terminalSIMQMIStartupSpacing)
		synctest.Wait()
		require.Empty(t, started, "a second cloud QMI bootstrap must wait for the first")

		close(firstDone)
		synctest.Wait()
		require.Empty(t, started, "consecutive cloud QMI starts must be spaced")
		time.Sleep(terminalSIMQMIStartupSpacing)
		synctest.Wait()
		require.Len(t, started, 1)
		require.Equal(t, "cloud-second", <-started)

		p.cancel()
		time.Sleep(terminalSIMQMIStartupSpacing)
		synctest.Wait()
		require.Empty(t, started, "shutdown must cancel the remaining startup queue")
	})
}

func TestTerminalSIMQMIStartupContinuesAfterWatchdogDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		devices := []config.DeviceConfig{
			{ID: "cloud-stuck", DeviceBackend: "qmi"},
			{ID: "cloud-next", DeviceBackend: "qmi"},
		}
		p := NewPool(&config.Config{Devices: devices})
		defer p.cancel()
		require.NoError(t, p.ReserveTerminalSIMDevices([]string{"cloud-stuck", "cloud-next"}))
		started := make(chan string, len(devices))
		p.startConfiguredDevices(devices, func(cfg config.DeviceConfig, _ string) {
			started <- cfg.ID
			if cfg.ID == "cloud-stuck" {
				<-p.ctx.Done()
			}
		})

		synctest.Wait()
		require.Len(t, started, 1)
		require.Equal(t, "cloud-stuck", <-started)
		time.Sleep(qmiWorkerBootstrapDeadline + terminalSIMQMIStartupSpacing)
		synctest.Wait()
		require.Len(t, started, 1)
		require.Equal(t, "cloud-next", <-started)
	})
}

func TestTerminalSIMQMIStartupRechecksConfigWhileQueued(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		devices := []config.DeviceConfig{
			{ID: "cloud-first", DeviceBackend: "qmi"},
			{ID: "cloud-deleted", DeviceBackend: "qmi"},
			{ID: "cloud-updated", DeviceBackend: "qmi", Name: "old"},
		}
		p := NewPool(&config.Config{Devices: devices})
		defer p.cancel()
		require.NoError(t, p.ReserveTerminalSIMDevices([]string{"cloud-first", "cloud-deleted", "cloud-updated"}))
		var managed atomic.Value
		managed.Store(devices)
		p.managedDeviceSource = func() []config.DeviceConfig {
			return managed.Load().([]config.DeviceConfig)
		}
		started := make(chan config.DeviceConfig, len(devices))
		p.startConfiguredDevices(devices, func(cfg config.DeviceConfig, _ string) {
			started <- cfg
		})

		synctest.Wait()
		require.Len(t, started, 1)
		require.Equal(t, "cloud-first", (<-started).ID)
		managed.Store([]config.DeviceConfig{
			{ID: "cloud-first", DeviceBackend: "qmi"},
			{ID: "cloud-updated", DeviceBackend: "qmi", Name: "new"},
		})
		time.Sleep(2 * terminalSIMQMIStartupSpacing)
		synctest.Wait()
		require.Len(t, started, 1)
		updated := <-started
		require.Equal(t, "cloud-updated", updated.ID)
		require.Equal(t, "new", updated.Name)
	})
}
