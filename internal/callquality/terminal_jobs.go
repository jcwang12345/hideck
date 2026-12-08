package callquality

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

const terminalLease = 90 * time.Second
const terminalInputLimit = 116 << 20
const terminalResultLimit = 2 << 20

const terminalMatch = `substr(c.device_id, 1, ?) = ? AND
	(q.enterprise_id = 'user:' || c.user_id OR EXISTS
	 (SELECT 1 FROM call_quality_enterprise_access WHERE enterprise_id = q.enterprise_id AND enabled))`

type terminalJob struct {
	CallID          string `json:"-"`
	RunToken        string `json:"run_token"`
	AudioMode       string `json:"audio_mode"`
	RecordingName   string `json:"-"`
	DurationSeconds int64  `json:"duration_seconds"`
	Attempts        int    `json:"-"`
}

type terminalResult struct {
	Segments   []Segment `json:"segments"`
	AudioMode  string    `json:"audio_mode"`
	DurationMS int64     `json:"duration_ms"`
	Failure    string    `json:"failure"`
}

// ServeTerminalJob is called only after the terminal's existing credential has
// been checked. Every query also binds the job to that terminal's device prefix.
func (w Worker) ServeTerminalJob(out http.ResponseWriter, request *http.Request, terminalID, action string) {
	if !w.TerminalTranscription {
		http.NotFound(out, request)
		return
	}
	out.Header().Set("Cache-Control", "no-store")
	database := w.DB.WithContext(request.Context())
	now := time.Now().UTC()
	prefix := terminalID + "~"
	if action == "claim" {
		w.claimTerminalJob(out, database, prefix, now)
		return
	}
	token := request.Header.Get("X-Sky-Card-Quality-Run")
	if _, err := uuid.Parse(token); err != nil || len(token) != 36 {
		http.Error(out, "invalid transcription lease", http.StatusBadRequest)
		return
	}
	var job terminalJob
	err := database.Table("call_quality_jobs AS q").
		Select("q.call_id, q.run_token, q.audio_mode, q.attempts, c.recording_name, c.duration_seconds").
		Joins("JOIN voice_call_records c ON c.call_id = q.call_id").
		Where(terminalMatch, len(prefix), prefix).
		Where("q.status = ? AND q.run_token = ? AND q.next_run > ? AND q.remote_duration_ms IS NULL AND q.semantic_rows IS NULL", Processing, token, now).
		Take(&job).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		http.Error(out, "transcription lease expired", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(out, "transcription queue unavailable", http.StatusServiceUnavailable)
		return
	}
	lease := database.Model(&Job{}).
		Where("call_id = ? AND run_token = ? AND status = ? AND next_run > ?", job.CallID, token, Processing, now)
	switch action {
	case "audio":
		w.serveTerminalAudio(out, request, job)
	case "renew":
		// Preserve the original claim timestamp while the terminal is working.
		writeTerminalUpdate(out, lease.UpdateColumn("next_run", now.Add(terminalLease)))
	case "result":
		writeTerminalResult(out, request, lease, job, now)
	default:
		http.NotFound(out, request)
	}
}

func (w Worker) claimTerminalJob(out http.ResponseWriter, database *gorm.DB, prefix string, now time.Time) {
	var job terminalJob
	err := database.Transaction(func(tx *gorm.DB) error {
		var claim struct{ CallID string }
		// Claim atomically. A retry or duplicate agent cannot take a second job
		// for a terminal until its existing audio lease completes or expires.
		err := tx.Raw(`UPDATE call_quality_jobs SET status = ?, attempts = attempts + 1, run_token = ?, next_run = ?, updated_at = ?
			WHERE call_id = (
			 SELECT q.call_id FROM call_quality_jobs q JOIN voice_call_records c ON c.call_id = q.call_id
			 WHERE q.status IN (?, ?) AND q.next_run <= ? AND c.recording_name <> ''
			  AND q.remote_duration_ms IS NULL AND q.semantic_rows IS NULL AND `+terminalMatch+`
			  AND NOT EXISTS (
			   SELECT 1 FROM call_quality_jobs active JOIN voice_call_records vc ON vc.call_id = active.call_id
			   WHERE substr(vc.device_id, 1, ?) = ? AND active.status = ? AND active.next_run > ?
			    AND active.remote_duration_ms IS NULL AND active.semantic_rows IS NULL)
			 ORDER BY q.next_run, q.call_id LIMIT 1) RETURNING call_id`,
			Processing, uuid.NewString(), now.Add(terminalLease), now, Queued, Processing, now,
			len(prefix), prefix, len(prefix), prefix, Processing, now).Scan(&claim).Error
		if err != nil || claim.CallID == "" {
			return err
		}
		return tx.Table("call_quality_jobs AS q").Select("q.call_id, q.run_token, q.audio_mode, c.duration_seconds").
			Joins("JOIN voice_call_records c ON c.call_id = q.call_id").Where("q.call_id = ?", claim.CallID).Take(&job).Error
	})
	if err != nil {
		http.Error(out, "transcription queue unavailable", http.StatusServiceUnavailable)
		return
	}
	if job.CallID == "" {
		out.WriteHeader(http.StatusNoContent)
		return
	}
	out.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(out).Encode(job)
}

func (w Worker) serveTerminalAudio(out http.ResponseWriter, request *http.Request, job terminalJob) {
	if filepath.Base(job.RecordingName) != job.RecordingName || !strings.HasSuffix(job.RecordingName, ".mp3") {
		http.NotFound(out, request)
		return
	}
	root, err := os.OpenRoot(w.Directory)
	if err != nil {
		http.NotFound(out, request)
		return
	}
	defer root.Close()
	file, kind, err := openRecordingForTranscription(root, job.RecordingName, job.AudioMode)
	if err != nil {
		http.NotFound(out, request)
		return
	}
	defer file.Close()
	stat, err := file.Stat()
	if err != nil || !stat.Mode().IsRegular() || stat.Size() <= 0 {
		http.NotFound(out, request)
		return
	}
	if stat.Size() > terminalInputLimit {
		http.Error(out, "recording too large", http.StatusRequestEntityTooLarge)
		return
	}
	out.Header().Set("X-Sky-Card-Quality-Input", kind)
	out.Header().Set("Content-Type", "application/octet-stream")
	out.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	// Use a separate HTTPS connection from RTP and pace large recordings.
	block := make([]byte, 32<<10)
	tick := time.NewTicker(125 * time.Millisecond)
	defer tick.Stop()
	for remaining := stat.Size(); remaining > 0; {
		n, readErr := io.ReadFull(file, block[:min(int64(len(block)), remaining)])
		if readErr != nil {
			return
		}
		if _, err := out.Write(block[:n]); err != nil {
			return
		}
		remaining -= int64(n)
		if remaining != 0 {
			select {
			case <-request.Context().Done():
				return
			case <-tick.C:
			}
		}
	}
}

func writeTerminalResult(out http.ResponseWriter, request *http.Request, lease *gorm.DB, job terminalJob, now time.Time) {
	var result terminalResult
	decoder := json.NewDecoder(http.MaxBytesReader(out, request.Body, terminalResultLimit))
	if decoder.Decode(&result) != nil || decoder.Decode(new(any)) != io.EOF || !validTerminalResult(result) {
		http.Error(out, "invalid transcription result", http.StatusBadRequest)
		return
	}
	updates := map[string]any{"status": Queued, "run_token": "", "failure": "", "next_run": now}
	if result.Failure == "" {
		segments, err := JSON(result.Segments)
		if err != nil {
			http.Error(out, "invalid transcription result", http.StatusBadRequest)
			return
		}
		updates["segments"], updates["audio_mode"], updates["remote_duration_ms"] = segments, result.AudioMode, result.DurationMS
	} else {
		updates["status"] = Failed
		switch result.Failure {
		case "missing":
			updates["failure"] = "录音源文件不可用"
		case "too_long":
			updates["failure"] = ErrAudioLong.Error()
		case "timeout":
			updates["failure"] = "插卡终端语音转写超时"
		case "transcriber":
			updates["failure"] = "插卡终端语音转写失败，可重试"
			if job.Attempts < 3 {
				updates["status"], updates["next_run"] = Queued, now.Add(time.Duration(job.Attempts)*30*time.Second)
			}
		}
	}
	writeTerminalUpdate(out, lease.Updates(updates))
}

func validTerminalResult(result terminalResult) bool {
	if result.Failure != "" {
		return result.Failure == "missing" || result.Failure == "too_long" || result.Failure == "timeout" || result.Failure == "transcriber"
	}
	if (result.AudioMode != "mixed" && result.AudioMode != "both" && result.AudioMode != "remote") ||
		result.DurationMS < 0 || result.DurationMS > maxSeconds*1000 || len(result.Segments) > 8192 {
		return false
	}
	for index, segment := range result.Segments {
		if segment.ID != index+1 || segment.StartMS < 0 || segment.EndMS <= segment.StartMS || segment.EndMS > maxSeconds*1000 ||
			(segment.Role != "agent" && segment.Role != "remote" && segment.Role != "unknown") || len(segment.Text) > 4096 || segment.Zh != "" {
			return false
		}
	}
	return true
}

func writeTerminalUpdate(out http.ResponseWriter, result *gorm.DB) {
	switch {
	case result.Error != nil:
		http.Error(out, "transcription queue unavailable", http.StatusServiceUnavailable)
	case result.RowsAffected != 1:
		http.Error(out, "transcription lease expired", http.StatusConflict)
	default:
		out.WriteHeader(http.StatusNoContent)
	}
}
