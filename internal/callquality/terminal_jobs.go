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
	"github.com/yibaiba/hideck/internal/terminal"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const legacyTerminalLease = 90 * time.Second
const terminalLease = 3 * time.Minute
const maxTerminalTranscriptions = 4
const terminalInputLimit = 116 << 20
const terminalResultLimit = 2 << 20
const terminalDownloadTimeout = 12 * time.Minute
const localTranscriptionWait = 2 * time.Minute
const sameWorkerRetryWait = 30 * time.Second

const recordingTerminal = `substr(c.device_id, 1, instr(c.device_id, '~') - 1)`
const terminalQualityAccess = `(q.enterprise_id = 'user:' || c.user_id OR EXISTS
	 (SELECT 1 FROM call_quality_enterprise_access WHERE enterprise_id = q.enterprise_id AND enabled))`

type terminalJob struct {
	CallID          string `json:"-"`
	OriginTerminal  string `json:"-"`
	RunToken        string `json:"run_token"`
	AudioMode       string `json:"audio_mode"`
	RecordingName   string `json:"-"`
	DurationSeconds int64  `json:"duration_seconds"`
	LeaseSeconds    int    `json:"lease_seconds"`
	Attempts        int    `json:"-"`
}

type terminalClaim struct {
	Slots int `json:"slots"`
}

type terminalResult struct {
	Segments   []Segment `json:"segments"`
	AudioMode  string    `json:"audio_mode"`
	DurationMS int64     `json:"duration_ms"`
	Failure    string    `json:"failure"`
}

// ServeTerminalJob is called only after the terminal's existing credential has
// been checked. Shared recordings can be read only by the worker holding the lease.
func (w Worker) ServeTerminalJob(out http.ResponseWriter, request *http.Request, terminalID, action string, peers []terminal.QualityPeer) {
	if !w.TerminalTranscription {
		http.NotFound(out, request)
		return
	}
	out.Header().Set("Cache-Control", "no-store")
	database := w.DB.WithContext(request.Context())
	now := time.Now().UTC()
	work, finish := w.Schedule.workContext(request.Context())
	defer finish()
	if action == "claim" {
		if work == nil || work.Err() != nil {
			out.WriteHeader(http.StatusNoContent)
			return
		}
		claim := terminalClaim{Slots: 1}
		decoder := json.NewDecoder(http.MaxBytesReader(out, request.Body, 128))
		if err := decoder.Decode(&claim); err != nil && !errors.Is(err, io.EOF) {
			http.Error(out, "invalid transcription capacity", http.StatusBadRequest)
			return
		}
		w.claimTerminalJob(out, database.WithContext(work), terminalID, peers, now, max(1, min(claim.Slots, maxTerminalTranscriptions)))
		return
	}
	token := request.Header.Get("X-Sky-Card-Quality-Run")
	if _, err := uuid.Parse(token); err != nil || len(token) != 36 {
		http.Error(out, "invalid transcription lease", http.StatusBadRequest)
		return
	}
	origins := []string{terminalID}
	for _, node := range peers {
		origins = append(origins, node.ID)
	}
	var job terminalJob
	err := database.Table("call_quality_jobs AS q").
		Select("q.call_id, q.run_token, q.audio_mode, q.attempts, c.recording_name, c.duration_seconds").
		Joins("JOIN voice_call_records c ON c.call_id = q.call_id").
		Where(terminalQualityAccess).
		Where(recordingTerminal+" IN ?", origins).
		Where("COALESCE(NULLIF(q.terminal_worker_id, ''), "+recordingTerminal+") = ?", terminalID).
		Where("q.status = ? AND q.run_token = ? AND q.next_run > ? AND q.remote_duration_ms IS NULL AND q.semantic_rows IS NULL", Processing, token, now).
		Take(&job).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if work == nil || work.Err() != nil {
			out.Header().Set("X-Sky-Card-Quality-State", "paused")
		}
		http.Error(out, "transcription lease expired", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(out, "transcription queue unavailable", http.StatusServiceUnavailable)
		return
	}
	lease := database.Model(&Job{}).
		Where("call_id = ? AND run_token = ? AND status = ? AND next_run > ?", job.CallID, token, Processing, now)
	if (action == "audio" || action == "renew") && (work == nil || work.Err() != nil) {
		if err := returnQualityJob(lease, now).Error; err != nil {
			http.Error(out, "transcription queue unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("X-Sky-Card-Quality-State", "paused")
		http.Error(out, "transcription paused", http.StatusConflict)
		return
	}
	switch action {
	case "audio":
		w.serveTerminalAudio(out, request.WithContext(work), job)
	case "renew":
		// Preserve the original claim timestamp while the terminal is working.
		writeTerminalUpdate(out, lease.UpdateColumn("next_run", now.Add(terminalLease)))
	case "result":
		writeTerminalResult(out, request, lease, job, now)
	default:
		http.NotFound(out, request)
	}
}

func (w Worker) claimTerminalJob(out http.ResponseWriter, database *gorm.DB, terminalID string, peers []terminal.QualityPeer, now time.Time, slots int) {
	var job terminalJob
	err := database.Transaction(func(tx *gorm.DB) error {
		candidate := tx.Table("call_quality_jobs AS q").Select("q.call_id").
			Joins("JOIN voice_call_records AS c ON c.call_id = q.call_id").
			Where("q.status = ? AND q.next_run <= ? AND c.recording_name <> ''", Queued, now).
			Where("q.remote_duration_ms IS NULL AND q.semantic_rows IS NULL").
			Where(terminalQualityAccess).
			Where(`(
				SELECT count(*) FROM call_quality_jobs AS active JOIN voice_call_records AS vc ON vc.call_id = active.call_id
				WHERE COALESCE(NULLIF(active.terminal_worker_id, ''), substr(vc.device_id, 1, instr(vc.device_id, '~') - 1)) = ?
				AND active.status = ? AND active.next_run > ?
				AND active.remote_duration_ms IS NULL AND active.semantic_rows IS NULL) < ?`, terminalID, Processing, now, slots)

		if len(peers) == 0 {
			candidate = candidate.Where(recordingTerminal+" = ?", terminalID)
		} else {
			group := make([]string, 0, len(peers))
			var offline []string
			for _, node := range peers {
				group = append(group, node.ID)
				if !node.Online {
					offline = append(offline, node.ID)
				}
			}
			candidate = candidate.Where(recordingTerminal+` = ? OR (`+recordingTerminal+` IN ? AND (
				`+recordingTerminal+` IN ? OR COALESCE(q.created_at, q.updated_at) <= ?
				OR (q.failure <> '' AND q.failure <> ?)))`, terminalID, group, offline, now.Add(-localTranscriptionWait), SchedulePauseReason)
			if len(offline) != len(group) {
				// Give another worker a chance after a failed attempt. An online peer
				// may lack a transcriber, so the previous worker can still retry shortly.
				candidate = candidate.Where(`q.terminal_worker_id <> ? OR q.failure IS NULL OR q.failure IN ('', ?) OR q.next_run <= ?`,
					terminalID, SchedulePauseReason, now.Add(-sameWorkerRetryWait))
			}
		}
		candidate = candidate.Clauses(clause.OrderBy{Expression: clause.Expr{
			SQL:  "CASE WHEN " + recordingTerminal + " = ? THEN 0 ELSE 1 END, CASE WHEN q.failure = ? THEN 0 ELSE 1 END, q.next_run, q.call_id",
			Vars: []any{terminalID, SchedulePauseReason},
		}}).Limit(1)

		var claim struct{ CallID string }
		// Count leases and claim in the same write, including requests from
		// duplicate agent sessions for the same terminal.
		err := tx.Raw(`UPDATE call_quality_jobs
			SET status = ?, attempts = attempts + 1, run_token = ?, terminal_worker_id = ?, next_run = ?, updated_at = ?, failure = ''
			WHERE call_id = (?) RETURNING call_id`,
			Processing, uuid.NewString(), terminalID, now.Add(terminalLease), now, candidate).Scan(&claim).Error
		if err != nil || claim.CallID == "" {
			return err
		}
		return tx.Table("call_quality_jobs AS q").Select("q.call_id, q.run_token, q.audio_mode, c.duration_seconds, "+recordingTerminal+" AS origin_terminal").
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
	if job.OriginTerminal != terminalID {
		logger.Info("组内终端领取质检转写任务", "origin", job.OriginTerminal, "worker", terminalID)
	}
	job.LeaseSeconds = int(terminalLease / time.Second)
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
	file, kind, err := terminalRecordingInput(root, job)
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
	controller := http.NewResponseController(out)
	if err := controller.SetWriteDeadline(time.Now().Add(terminalDownloadTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		http.Error(out, "recording stream unavailable", http.StatusServiceUnavailable)
		return
	}
	out.Header().Set("X-Sky-Card-Quality-Input", kind)
	out.Header().Set("Content-Type", "application/octet-stream")
	out.Header().Set("Content-Length", strconv.FormatInt(stat.Size(), 10))
	// Use a separate HTTPS connection from RTP and pace large recordings.
	block := make([]byte, 64<<10)
	tick := time.NewTicker(125 * time.Millisecond)
	defer tick.Stop()
	for remaining := stat.Size(); remaining > 0; {
		n, readErr := io.ReadFull(file, block[:min(int64(len(block)), remaining)])
		if readErr != nil {
			logger.Warn("读取质检录音中断", "remaining_bytes", remaining, "err", readErr)
			return
		}
		if _, err := out.Write(block[:n]); err != nil {
			if request.Context().Err() == nil {
				logger.Warn("传输质检录音中断", "remaining_bytes", remaining, "err", err)
			}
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

func terminalRecordingInput(root *os.Root, job terminalJob) (*os.File, string, error) {
	// A mixed recording can be retried using its smaller playback file.
	// Keep the original stereo input for reviews that need speaker separation.
	if job.AudioMode == "mixed" && job.Attempts > 1 {
		file, err := root.Open(job.RecordingName)
		if !errors.Is(err, os.ErrNotExist) {
			return file, "mp3", err
		}
	}
	return openRecordingForTranscription(root, job.RecordingName, job.AudioMode)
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
		case "download":
			updates["failure"] = "录音下载失败或不完整"
		case "transcriber":
			updates["failure"] = "插卡终端语音转写失败"
		}
		if job.Attempts < 3 && result.Failure != "missing" && result.Failure != "too_long" {
			updates["status"], updates["next_run"] = Queued, now.Add(time.Duration(job.Attempts)*30*time.Second)
		}
	}
	writeTerminalUpdate(out, lease.Updates(updates))
}

func validTerminalResult(result terminalResult) bool {
	if result.Failure != "" {
		return result.Failure == "missing" || result.Failure == "too_long" || result.Failure == "timeout" || result.Failure == "transcriber" || result.Failure == "download"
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
