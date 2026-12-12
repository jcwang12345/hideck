//go:build (!darwin && !linux) || qmi_terminal

package audiotranscode

import (
	"errors"
	"runtime"
)

func loadAMRNBRealtimeAPI() (*amrRealtimeAPI, error) {
	return nil, errors.New("AMR realtime codec is unavailable on " + runtime.GOOS)
}

func loadAMRWBRealtimeAPI() (*amrRealtimeAPI, error) {
	return nil, errors.New("AMR-WB realtime codec is unavailable on " + runtime.GOOS)
}
