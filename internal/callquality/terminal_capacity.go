package callquality

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

func terminalTranscriptionSlots() int {
	cores := min(runtime.NumCPU(), runtime.GOMAXPROCS(0))
	policies, _ := filepath.Glob("/sys/devices/system/cpu/cpufreq/policy*/cpuinfo_max_freq")
	var maxMHz int
	for _, path := range policies {
		value, _ := os.ReadFile(path)
		khz, _ := strconv.Atoi(strings.TrimSpace(string(value)))
		maxMHz = max(maxMHz, khz/1000)
	}
	var totalKiB, availableKiB int
	info, _ := os.ReadFile("/proc/meminfo")
	for _, line := range strings.Split(string(info), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalKiB, _ = strconv.Atoi(fields[1])
		case "MemAvailable:":
			availableKiB, _ = strconv.Atoi(fields[1])
		}
	}
	return transcriptionSlots(cores, maxMHz, totalKiB/1024, availableKiB/1024)
}

func transcriptionSlots(cores, maxMHz, totalMiB, availableMiB int) int {
	// A worker needs room for the model, decoded audio and both channels'
	// temporary buffers. Keep at least half the CPU cores for other services.
	if availableMiB > 0 && availableMiB < 640 {
		return 0
	}
	if maxMHz < 2200 || totalMiB < 3500 || availableMiB < 2304 {
		return 1
	}
	return min(maxTerminalTranscriptions, max(1, cores/2), (availableMiB-768)/768)
}
