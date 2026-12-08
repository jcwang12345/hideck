package callquality

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/logger"
)

// RunTerminalTranscription keeps Whisper separate from the SIP/RTP work and
// claims one job at a time from the center using the terminal's identity.
func RunTerminalTranscription(ctx context.Context, agent *terminal.Agent, whisper Whisper, idle func() bool) {
	if !whisper.Available() {
		return
	}
	if err := os.MkdirAll(whisper.TempDir, 0o700); err != nil {
		logger.Warn("插卡终端质检临时目录不可用", "err", err)
		return
	}
	for ctx.Err() == nil {
		if idle() {
			job, ok := claimVoiceJob(ctx, agent)
			if ok {
				runVoiceJob(ctx, agent, whisper, job)
			}
		}
		if !waitForTerminalQuality(ctx, 5*time.Second) {
			return
		}
	}
}

func waitForTerminalQuality(ctx context.Context, interval time.Duration) bool {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

func claimVoiceJob(ctx context.Context, agent *terminal.Agent) (terminalJob, bool) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var job terminalJob
	response, err := agent.QualityRequest(ctx, http.MethodPost, "claim", "", nil)
	if err != nil {
		return job, false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return job, false
	}
	err = json.NewDecoder(io.LimitReader(response.Body, 4096)).Decode(&job)
	return job, err == nil && job.RunToken != ""
}

func runVoiceJob(ctx context.Context, agent *terminal.Agent, whisper Whisper, job terminalJob) {
	ctx, release := context.WithCancel(ctx)
	defer release()
	go renewVoiceJob(ctx, release, agent, job.RunToken)
	work, stopWork := context.WithTimeout(ctx, 2*time.Hour)
	result, ready := transcribeVoiceJob(work, agent, whisper, job)
	stopWork()
	if !ready || ctx.Err() != nil {
		return
	}
	body, err := json.Marshal(result)
	if err != nil || len(body) > terminalResultLimit {
		body = []byte(`{"failure":"transcriber"}`)
	}
	for attempt := 0; attempt < 3; attempt++ {
		send, cancel := context.WithTimeout(ctx, 8*time.Second)
		response, err := agent.QualityRequest(send, http.MethodPost, "result", job.RunToken, bytes.NewReader(body))
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusNoContent || response.StatusCode == http.StatusConflict {
				cancel()
				return
			}
		}
		cancel()
		if !waitForTerminalQuality(ctx, time.Second) {
			return
		}
	}
}

func renewVoiceJob(ctx context.Context, release context.CancelFunc, agent *terminal.Agent, token string) {
	last := time.Now()
	for waitForTerminalQuality(ctx, 20*time.Second) {
		renew, cancel := context.WithTimeout(ctx, 6*time.Second)
		response, err := agent.QualityRequest(renew, http.MethodPost, "renew", token, nil)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusNoContent {
				last = time.Now()
			} else if response.StatusCode == http.StatusConflict || response.StatusCode == http.StatusUnauthorized {
				cancel()
				release()
				return
			}
		}
		cancel()
		if time.Since(last) >= terminalLease-15*time.Second {
			release()
			return
		}
	}
}

func transcribeVoiceJob(ctx context.Context, agent *terminal.Agent, whisper Whisper, job terminalJob) (terminalResult, bool) {
	work, err := os.MkdirTemp(whisper.TempDir, "recording-")
	if err != nil {
		return terminalResult{Failure: "transcriber"}, true
	}
	defer os.RemoveAll(work)
	download, cancel := context.WithTimeout(ctx, 12*time.Minute)
	failure, fetched := downloadVoiceJob(download, agent, job, work)
	cancel()
	if !fetched {
		return terminalResult{Failure: failure}, failure != ""
	}
	logger.Info("插卡终端开始本地语音转写", "录音秒数", job.DurationSeconds)
	segments, mode, duration, err := whisper.Transcribe(ctx, work, "recording.mp3", job.AudioMode, job.DurationSeconds)
	switch {
	case err == nil:
		logger.Info("插卡终端本地语音转写完成", "录音秒数", job.DurationSeconds, "分句数", len(segments))
		return terminalResult{Segments: segments, AudioMode: mode, DurationMS: duration}, true
	case errors.Is(err, ErrAudioLong):
		return terminalResult{Failure: "too_long"}, true
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return terminalResult{Failure: "timeout"}, true
	default:
		return terminalResult{Failure: "transcriber"}, true
	}
}

func downloadVoiceJob(ctx context.Context, agent *terminal.Agent, job terminalJob, dir string) (string, bool) {
	response, err := agent.QualityRequest(ctx, http.MethodGet, "audio", job.RunToken, nil)
	if err != nil {
		return "", false
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return "missing", false
	case http.StatusRequestEntityTooLarge:
		return "too_long", false
	default:
		return "", false
	}
	var file string
	switch response.Header.Get("X-Sky-Card-Quality-Input") {
	case "sidecar":
		file = Sidecar("recording.mp3")
	case "wav":
		file = "recording.wav"
	case "mp3":
		file = "recording.mp3"
	default:
		return "", false
	}
	if response.ContentLength > terminalInputLimit {
		return "too_long", false
	}
	output, err := os.OpenFile(filepath.Join(dir, file), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "transcriber", false
	}
	size, err := io.Copy(output, io.LimitReader(response.Body, terminalInputLimit+1))
	if errors.Join(err, output.Close()) != nil || size <= 0 || (response.ContentLength >= 0 && size < response.ContentLength) {
		return "", false
	}
	if size > terminalInputLimit {
		return "too_long", false
	}
	return "", true
}
