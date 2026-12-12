package callquality

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/logger"
)

// RunTerminalTranscription budgets low-priority Whisper workers on each terminal.
func RunTerminalTranscription(ctx context.Context, agent *terminal.Agent, whisper Whisper, idle func() bool) {
	if !whisper.Available() {
		return
	}
	if err := os.MkdirAll(whisper.TempDir, 0o700); err != nil {
		logger.Warn("插卡终端质检临时目录不可用", "err", err)
		return
	}
	var jobs sync.WaitGroup
	defer jobs.Wait()
	finished := make(chan struct{}, maxTerminalTranscriptions)
	active, lastSlots := 0, -1
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		slots := terminalTranscriptionSlots()
		if slots != lastSlots {
			logger.Info("终端转写并发调整", "slots", slots, "active", active)
			lastSlots = slots
		}
		if active < slots && idle() {
			job, ok := claimVoiceJob(ctx, agent, slots)
			if ok {
				active++
				jobs.Go(func() {
					defer func() { finished <- struct{}{} }()
					runVoiceJob(ctx, agent, whisper, job)
				})
			}
		}
		select {
		case <-finished:
			active--
		case <-ticker.C:
		case <-ctx.Done():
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

func claimVoiceJob(ctx context.Context, agent *terminal.Agent, slots int) (terminalJob, bool) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var job terminalJob
	capacity, _ := json.Marshal(terminalClaim{Slots: slots})
	response, err := agent.QualityRequest(ctx, http.MethodPost, "claim", "", bytes.NewReader(capacity))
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
	lease := legacyTerminalLease
	if job.LeaseSeconds > 0 && job.LeaseSeconds <= int(terminalLease/time.Second) {
		lease = time.Duration(job.LeaseSeconds) * time.Second
	}
	go renewVoiceJob(ctx, release, agent, job.RunToken, lease)
	work, stopWork := context.WithTimeout(ctx, 2*time.Hour)
	result := transcribeVoiceJob(work, agent, whisper, job)
	stopWork()
	if ctx.Err() != nil {
		return
	}
	body, err := json.Marshal(result)
	if err != nil || len(body) > terminalResultLimit {
		body = []byte(`{"failure":"transcriber"}`)
	}
	submit, stopSubmit := context.WithTimeout(ctx, 2*time.Minute)
	defer stopSubmit()
	for attempt := 1; submit.Err() == nil; attempt++ {
		send, cancel := context.WithTimeout(submit, 8*time.Second)
		response, err := agent.QualityRequest(send, http.MethodPost, "result", job.RunToken, bytes.NewReader(body))
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusNoContent {
				cancel()
				return
			}
			if response.StatusCode == http.StatusConflict {
				logger.Info("质检结果提交时任务已释放", "state", response.Header.Get("X-Sky-Card-Quality-State"))
				cancel()
				return
			}
			if response.StatusCode < 500 && response.StatusCode != http.StatusTooManyRequests {
				logger.Warn("中心服务拒绝质检结果", "status", response.StatusCode)
				cancel()
				return
			}
			err = fmt.Errorf("HTTP %d", response.StatusCode)
		}
		cancel()
		if submit.Err() == nil {
			logger.Warn("提交质检结果失败", "attempt", attempt, "err", err)
		}
		if !waitForTerminalQuality(submit, 5*time.Second) {
			return
		}
	}
}

func renewVoiceJob(ctx context.Context, release context.CancelFunc, agent *terminal.Agent, token string, lease time.Duration) {
	last := time.Now()
	interval := 20 * time.Second
	for waitForTerminalQuality(ctx, interval) {
		renew, cancel := context.WithTimeout(ctx, 8*time.Second)
		response, err := agent.QualityRequest(renew, http.MethodPost, "renew", token, nil)
		interval = 5 * time.Second
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusNoContent {
				last = time.Now()
				interval = 20 * time.Second
			} else if response.StatusCode == http.StatusConflict || response.StatusCode == http.StatusUnauthorized {
				logger.Info("终端质检已停止", "status", response.StatusCode, "state", response.Header.Get("X-Sky-Card-Quality-State"))
				cancel()
				release()
				return
			} else {
				err = fmt.Errorf("HTTP %d", response.StatusCode)
			}
		}
		cancel()
		if err != nil && ctx.Err() == nil {
			logger.Warn("质检续租请求失败，将重试", "err", err)
		}
		if time.Since(last) >= lease-15*time.Second {
			logger.Warn("质检续租超时，等待服务器回收任务")
			release()
			return
		}
	}
}

func transcribeVoiceJob(ctx context.Context, agent *terminal.Agent, whisper Whisper, job terminalJob) terminalResult {
	work, err := os.MkdirTemp(whisper.TempDir, "recording-")
	if err != nil {
		return terminalResult{Failure: "transcriber"}
	}
	defer os.RemoveAll(work)
	started := time.Now()
	if failure := downloadVoiceJob(ctx, agent, job, work); failure != "" {
		return terminalResult{Failure: failure}
	}
	downloadElapsed := time.Since(started)
	started = time.Now()
	logger.Info("插卡终端开始本地语音转写", "录音秒数", job.DurationSeconds, "下载毫秒", downloadElapsed.Milliseconds())
	segments, mode, duration, err := whisper.Transcribe(ctx, work, "recording.mp3", job.AudioMode, job.DurationSeconds)
	switch {
	case err == nil:
		logger.Info("插卡终端本地语音转写完成", "录音秒数", job.DurationSeconds, "转写毫秒", time.Since(started).Milliseconds(), "分句数", len(segments))
		return terminalResult{Segments: segments, AudioMode: mode, DurationMS: duration}
	case errors.Is(err, ErrAudioLong):
		return terminalResult{Failure: "too_long"}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return terminalResult{Failure: "timeout"}
	default:
		if ctx.Err() == nil {
			logger.Warn("插卡终端转写执行失败", "录音秒数", job.DurationSeconds, "err", err)
		}
		return terminalResult{Failure: "transcriber"}
	}
}

func downloadVoiceJob(ctx context.Context, agent *terminal.Agent, job terminalJob, dir string) string {
	download, cancel := context.WithTimeout(ctx, terminalDownloadTimeout)
	defer cancel()
	response, err := agent.QualityRequest(download, http.MethodGet, "audio", job.RunToken, nil)
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("请求质检录音失败", "err", err)
		}
		return "download"
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return "missing"
	case http.StatusRequestEntityTooLarge:
		return "too_long"
	default:
		logger.Warn("质检录音请求未成功", "status", response.StatusCode, "state", response.Header.Get("X-Sky-Card-Quality-State"))
		return "download"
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
		logger.Warn("质检录音响应缺少有效格式")
		return "download"
	}
	if response.ContentLength > terminalInputLimit {
		return "too_long"
	}
	output, err := os.OpenFile(filepath.Join(dir, file), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		logger.Warn("创建质检录音临时文件失败", "err", err)
		return "download"
	}
	size, err := io.Copy(output, io.LimitReader(response.Body, terminalInputLimit+1))
	if err := errors.Join(err, output.Close()); err != nil || size <= 0 || (response.ContentLength >= 0 && size < response.ContentLength) {
		if ctx.Err() == nil {
			logger.Warn("质检录音接收不完整", "received_bytes", size, "expected_bytes", response.ContentLength, "err", err)
		}
		return "download"
	}
	if size > terminalInputLimit {
		return "too_long"
	}
	return ""
}
