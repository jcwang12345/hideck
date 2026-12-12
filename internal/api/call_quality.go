package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/terminal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Server) StartCallQuality(worker callquality.Worker) {
	s.callQuality = &worker
	ctx, cancel := context.WithCancel(context.Background())
	s.callQualityCancel = cancel
	s.callQualityDone = make(chan struct{})
	go func() {
		defer close(s.callQualityDone)
		worker.Run(ctx)
	}()
}

func (s *Server) serveTerminalCallQuality(c *gin.Context) {
	if s.callQuality == nil {
		c.Status(http.StatusServiceUnavailable)
		return
	}
	id, ok := s.networkTerminals.AuthenticateHTTP(c.Request)
	if !ok {
		c.Status(http.StatusUnauthorized)
		return
	}
	action := strings.TrimPrefix(c.Request.URL.Path, terminal.QualityPath)
	s.callQuality.ServeTerminalJob(c.Writer, c.Request, id, action, s.networkTerminals.QualityPeers(id))
}

func (s *Server) registerCallQualityRoutes(api *gin.RouterGroup) {
	group := api.Group("/call-quality")
	group.GET("/calls", s.listQualityCalls)
	group.GET("/calls/:id", s.getQualityCall)
	group.GET("/calls/:id/audio", s.qualityAudio)
	group.POST("/calls/:id/queue", s.queueQualityCall)
	group.PATCH("/calls/:id/roles", s.saveQualityRoles)
	group.POST("/calls/:id/semantic", s.queueSemanticQuality)
	group.POST("/calls/:id/reviews", s.reviewQualityCall)
	group.GET("/rules", s.listQualityRules)
	group.PUT("/rules", s.saveQualityRule)
	group.GET("/enterprises", RequireRole(identity.RoleAdmin), s.qualityEnterpriseAccess)
	group.PUT("/enterprises/:id", RequireRole(identity.RoleAdmin), s.setQualityEnterpriseAccess)
}

func (s *Server) qualityPermission(ctx context.Context, principal identity.Principal) bool {
	if s.callQuality == nil || principal.UserID == "" {
		return false
	}
	if principal.Role == identity.RoleAdmin {
		return true
	}
	if principal.EnterpriseRole != identity.EnterpriseAdmin || principal.EnterpriseID == "" {
		return false
	}
	var count int64
	err := s.callQuality.DB.WithContext(ctx).Model(&callquality.EnterpriseAccess{}).
		Where("enterprise_id = ? AND enabled = ?", principal.EnterpriseID, true).Count(&count).Error
	return err == nil && count == 1
}

func (s *Server) qualityScope(c *gin.Context) (*gorm.DB, string, bool) {
	principal, found := CurrentPrincipal(c)
	if !found || !s.qualityPermission(c.Request.Context(), principal) {
		abortAuthorization(c, http.StatusForbidden, "forbidden", "当前账号未获得通话质检权限")
		return nil, "", false
	}
	scope := principal.EnterpriseID
	if principal.Role == identity.RoleAdmin {
		scope = "user:" + principal.UserID
	}
	return s.callQuality.DB.WithContext(c.Request.Context()), scope, true
}

type qualityCall struct {
	ID              string        `json:"id"`
	Username        string        `json:"username"`
	Peer            string        `json:"peer"`
	SourceNumber    string        `json:"source_number"`
	Direction       string        `json:"direction"`
	StartedAt       time.Time     `json:"started_at"`
	DurationSeconds int64         `json:"duration_seconds"`
	RecordingName   string        `json:"-"`
	Status          string        `json:"status"`
	Suspected       int           `json:"suspected"`
	NeedsReview     int           `json:"needs_review"`
	Scope           string        `json:"-"`
	Queue           *qualityQueue `json:"queue,omitempty" gorm:"-"`
	NextRun         *time.Time    `json:"-"`
	Attempts        int           `json:"-"`
	Failure         string        `json:"-"`
	HasTranscript   bool          `json:"-"`
}

type qualityQueue struct {
	State  string     `json:"state"`
	Reason string     `json:"reason,omitempty"`
	Next   *time.Time `json:"next_at,omitempty"`
}

func (row *qualityCall) describeQueue(schedule *callquality.ScheduleStatus, now time.Time) {
	if row.Status != callquality.Queued {
		return
	}
	queue := qualityQueue{State: "waiting_terminal", Reason: row.Failure}
	if row.HasTranscript {
		queue.State = "waiting_review"
	}
	delayed := row.NextRun != nil && row.NextRun.After(now)
	if row.Failure != callquality.SchedulePauseReason && (row.Failure != "" || !row.HasTranscript && row.Attempts > 0 || delayed) {
		queue.State = "retry"
		if delayed {
			queue.Next = row.NextRun
		}
	}
	if schedule != nil {
		switch schedule.State {
		case "busy":
			queue.State, queue.Reason = "paused", "通话占用达到 50%，已让路给通话"
		case "unavailable":
			queue.State, queue.Reason = "paused", "暂未取得可通话卡状态"
		case "waiting":
			queue.State = "scheduled"
			if row.Failure == callquality.SchedulePauseReason {
				queue.State = "paused"
			}
		}
		if (queue.State == "paused" || queue.State == "scheduled") && schedule.Next.After(now) {
			queue.Next = &schedule.Next
		}
	}
	row.Queue = &queue
}

const qualityCallFields = `c.call_id AS id, COALESCE(u.username, '') AS username, c.peer, c.source_number, c.direction,
	c.started_at, c.duration_seconds, c.recording_name, COALESCE(q.status, 'unprocessed') AS status, COALESCE(q.enterprise_id, '') AS scope,
	q.next_run, COALESCE(q.attempts, 0) AS attempts, COALESCE(q.failure, '') AS failure,
	(q.remote_duration_ms IS NOT NULL OR q.semantic_rows IS NOT NULL) AS has_transcript`

const effectiveQualityReview = `(SELECT r.decision FROM call_quality_reviews AS r
	WHERE r.call_id = c.call_id AND r.transcript_revision = q.transcript_revision AND r.rule_id = json_extract(f.value, '$.rule_id')
	ORDER BY r.id DESC LIMIT 1)`

const pendingQualityCondition = `json_extract(f.value, '$.result') IN ('suspected','needs_review')
	AND COALESCE(` + effectiveQualityReview + `, 'needs_review') = 'needs_review'`

const pendingQualityFinding = `EXISTS (SELECT 1 FROM json_each(q.findings) AS f WHERE ` + pendingQualityCondition + `)`

func (s *Server) qualityCalls(database *gorm.DB, scope string) *gorm.DB {
	query := database.Table("voice_call_records AS c").
		Joins("LEFT JOIN users AS u ON u.id = c.user_id").
		Joins("LEFT JOIN call_quality_jobs AS q ON q.call_id = c.call_id").
		Where("c.recording_name <> '' AND c.ended_at IS NOT NULL AND c.answered_at IS NOT NULL")
	if user, personal := strings.CutPrefix(scope, "user:"); personal {
		assigned := callquality.PlatformRuleAssignments(database, clause.Column{Table: "c", Name: "user_id"})
		return query.Where(`(c.user_id = ? AND (q.enterprise_id = ? OR q.call_id IS NULL)) OR
			(EXISTS (?) AND (q.enterprise_id = 'user:' || c.user_id OR
				(q.enterprise_id = u.enterprise_id AND EXISTS
					(SELECT 1 FROM call_quality_enterprise_access AS access WHERE access.enterprise_id = q.enterprise_id AND access.enabled))))`,
			user, scope, assigned)
	}
	return query.Where("q.enterprise_id = ?", scope)
}

func (s *Server) listQualityCalls(c *gin.Context) {
	database, scope, ok := s.qualityScope(c)
	if !ok {
		return
	}
	query := s.qualityCalls(database, scope)
	if status := c.Query("status"); status != "" {
		query = query.Where("COALESCE(q.status, 'unprocessed') = ?", status)
	}
	if name := strings.TrimSpace(c.Query("employee")); name != "" {
		query = query.Where("INSTR(LOWER(u.username), LOWER(?)) > 0", name)
	}
	if number := strings.TrimSpace(c.Query("number")); number != "" {
		query = query.Where("INSTR(c.peer, ?) > 0 OR INSTR(c.source_number, ?) > 0", number, number)
	}
	for _, filter := range []struct{ key, expression string }{{"from", "c.started_at >= ?"}, {"until", "c.started_at < ?"}} {
		if value := c.Query(filter.key); value != "" {
			at, err := time.Parse(time.RFC3339, value)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": "日期格式无效"})
				return
			}
			query = query.Where(filter.expression, at.UTC())
		}
	}
	if c.Query("review") == "pending" {
		query = query.Where(pendingQualityFinding)
	}
	var total int64
	if err := query.Count(&total).Error; err != nil {
		qualityError(c, err)
		return
	}
	page, _ := strconv.Atoi(c.Query("page"))
	page = max(1, min(1000000, page))
	rows := make([]qualityCall, 0)
	fields := qualityCallFields + `, (SELECT COUNT(*) FROM json_each(q.findings) WHERE json_extract(value, '$.result') = 'suspected') AS suspected,
		(SELECT COUNT(*) FROM json_each(q.findings) AS f WHERE ` + pendingQualityCondition + `) AS needs_review`
	err := query.Select(fields).Order("c.started_at DESC, c.id DESC").Limit(30).Offset((page - 1) * 30).Find(&rows).Error
	if err != nil {
		qualityError(c, err)
		return
	}
	schedule, now := s.callQuality.Schedule.Status(), time.Now()
	for i := range rows {
		rows[i].describeQueue(schedule, now)
	}
	c.JSON(http.StatusOK, gin.H{"calls": rows, "total": total, "transcriber_available": s.callQuality.TranscriptionAvailable(), "schedule": schedule})
}

func (s *Server) findQualityCall(c *gin.Context) (*gorm.DB, string, qualityCall, bool) {
	database, scope, ok := s.qualityScope(c)
	var row qualityCall
	if !ok {
		return nil, "", row, false
	}
	err := s.qualityCalls(database, scope).Select(qualityCallFields).Where("c.call_id = ?", c.Param("id")).Take(&row).Error
	if err != nil {
		qualityError(c, err)
		return nil, "", row, false
	}
	if row.Scope != "" {
		scope = row.Scope
	}
	return database, scope, row, true
}

func (s *Server) getQualityCall(c *gin.Context) {
	database, scope, row, ok := s.findQualityCall(c)
	if !ok {
		return
	}
	job := callquality.Job{CallID: row.ID, Status: "unprocessed"}
	result := database.Where("call_id = ? AND enterprise_id = ?", row.ID, scope).Find(&job)
	if result.Error != nil {
		qualityError(c, result.Error)
		return
	}
	reviews := make([]callquality.Review, 0)
	if result.RowsAffected > 0 {
		err := database.Table("call_quality_reviews AS r").Select("r.*, COALESCE(u.username, r.reviewer) AS reviewer").
			Joins("LEFT JOIN users AS u ON u.id = r.reviewer").Where("r.call_id = ? AND r.transcript_revision = ?", row.ID, job.TranscriptRevision).
			Order("r.id DESC").Find(&reviews).Error
		if err != nil {
			qualityError(c, err)
			return
		}
	}
	row.Status, row.Failure, row.NextRun = job.Status, job.Failure, &job.NextRun
	row.Attempts = job.Attempts
	row.HasTranscript = job.RemoteDurationMS != nil || job.SemanticRows != nil
	row.describeQueue(s.callQuality.Schedule.Status(), time.Now())
	c.JSON(http.StatusOK, gin.H{"call": row, "job": job, "reviews": reviews, "semantic_available": s.callQuality.DeepSeek.Available(),
		"agent_roles_ready": callquality.CanAssessAgent(job.AudioMode, job.Segments)})
}

func (s *Server) saveQualityRoles(c *gin.Context) {
	database, scope, row, ok := s.findQualityCall(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10)
	var input struct {
		Revision *int           `json:"transcript_revision"`
		Roles    map[int]string `json:"roles"`
	}
	if c.ShouldBindJSON(&input) != nil || input.Revision == nil || len(input.Roles) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择要标注的语句和说话人"})
		return
	}
	var job callquality.Job
	if err := database.Where("call_id = ? AND enterprise_id = ?", row.ID, scope).First(&job).Error; err != nil {
		qualityError(c, err)
		return
	}
	if job.Status != callquality.Ready || job.TranscriptRevision != *input.Revision {
		qualityError(c, errQualityRolesVersion)
		return
	}
	if job.AudioMode != "mixed" {
		c.JSON(http.StatusBadRequest, gin.H{"message": "只有单声道转写需要手动标注说话人"})
		return
	}
	changed, matched := false, 0
	for i, segment := range job.Segments {
		role, found := input.Roles[segment.ID]
		if !found {
			continue
		}
		if role != "agent" && role != "remote" {
			c.JSON(http.StatusBadRequest, gin.H{"message": "说话人只能选择我或客户"})
			return
		}
		matched++
		if segment.Role != role {
			job.Segments[i].Role = role
			job.Segments[i].Zh = ""
			changed = true
		}
	}
	if matched != len(input.Roles) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "所选语句不存在"})
		return
	}
	if changed {
		encoded, err := callquality.JSON(job.Segments)
		if err != nil {
			qualityError(c, err)
			return
		}
		result := database.Model(&callquality.Job{}).
			Where("call_id = ? AND enterprise_id = ? AND status = ? AND updated_at = ? AND transcript_revision = ?",
				row.ID, scope, callquality.Ready, job.UpdatedAt, job.TranscriptRevision).
			Updates(map[string]any{"segments": encoded, "findings": nil, "transcript_revision": job.TranscriptRevision + 1})
		if result.Error != nil {
			qualityError(c, result.Error)
			return
		}
		if result.RowsAffected != 1 {
			qualityError(c, errQualityRolesVersion)
			return
		}
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) queueSemanticQuality(c *gin.Context) {
	database, scope, row, ok := s.findQualityCall(c)
	if !ok {
		return
	}
	if !s.callQuality.DeepSeek.Available() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "DeepSeek 语义质检尚未配置"})
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10)
	var input struct {
		Confirmed          bool           `json:"confirmed"`
		Rows               map[int]string `json:"rows"`
		TranscriptRevision int            `json:"transcript_revision"`
	}
	if c.ShouldBindJSON(&input) != nil || !input.Confirmed || len(input.Rows) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请确认所有坐席片段已脱敏"})
		return
	}
	var job callquality.Job
	if err := database.Where("call_id = ? AND enterprise_id = ? AND status = ?", row.ID, scope, callquality.Ready).Take(&job).Error; err != nil {
		qualityError(c, err)
		return
	}
	if input.TranscriptRevision != job.TranscriptRevision {
		qualityError(c, errQualityRolesVersion)
		return
	}
	approved := make([]callquality.Segment, 0, len(input.Rows))
	for _, segment := range job.Segments {
		if segment.Role != "agent" {
			continue
		}
		text := strings.TrimSpace(input.Rows[segment.ID])
		if text == "" || len(text) > 4096 {
			c.JSON(http.StatusBadRequest, gin.H{"message": "请保留每句的脱敏文本，无法保留时填入占位符"})
			return
		}
		segment.Text, segment.Zh = text, ""
		approved = append(approved, segment)
	}
	if !callquality.CanAssessAgent(job.AudioMode, job.Segments) || len(input.Rows) != len(approved) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请先确认说话人，仅可提交标为「我」的语句"})
		return
	}
	encoded, err := callquality.JSON(approved)
	if err != nil {
		qualityError(c, err)
		return
	}
	result := database.Model(&callquality.Job{}).Where("call_id = ? AND enterprise_id = ? AND status = ? AND updated_at = ?", row.ID, scope, callquality.Ready, job.UpdatedAt).
		Updates(map[string]any{"semantic_rows": encoded, "status": callquality.Queued, "next_run": time.Now().UTC(), "attempts": 0})
	if result.Error != nil {
		qualityError(c, result.Error)
		return
	}
	if result.RowsAffected != 1 {
		c.JSON(http.StatusConflict, gin.H{"message": "质检任务状态已变化，请刷新后重试"})
		return
	}
	c.Status(http.StatusAccepted)
}

func (s *Server) qualityAudio(c *gin.Context) {
	_, _, row, ok := s.findQualityCall(c)
	if !ok {
		return
	}
	c.Params = append(c.Params, gin.Param{Key: "recording", Value: row.RecordingName})
	s.handleCommandRecording(c)
}

func (s *Server) queueQualityCall(c *gin.Context) {
	database, scope, row, ok := s.findQualityCall(c)
	if !ok {
		return
	}
	if !s.callQuality.TranscriptionAvailable() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "语音转写服务尚未配置"})
		return
	}
	err := database.Transaction(func(tx *gorm.DB) error {
		if row.Status == "unprocessed" {
			// A recording can move to archive between the UI list and this request.
			var exists int64
			if err := s.qualityCalls(tx, scope).Where("c.call_id = ?", row.ID).Count(&exists).Error; err != nil {
				return err
			}
			if exists == 0 {
				return gorm.ErrRecordNotFound
			}
			return callquality.Enqueue(tx, row.ID, scope, "mixed")
		}
		return tx.Model(&callquality.Job{}).Where("call_id = ? AND enterprise_id = ? AND status = ?", row.ID, scope, callquality.Failed).
			Updates(map[string]any{"status": callquality.Queued, "attempts": 0, "failure": "", "next_run": time.Now().UTC()}).Error
	})
	if err != nil {
		qualityError(c, err)
		return
	}
	c.Status(http.StatusAccepted)
}

func (s *Server) reviewQualityCall(c *gin.Context) {
	database, scope, row, ok := s.findQualityCall(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 4096)
	var input struct {
		RuleID             string `json:"rule_id"`
		Decision           string `json:"decision"`
		Note               string `json:"note"`
		TranscriptRevision int    `json:"transcript_revision"`
	}
	if c.ShouldBindJSON(&input) != nil || (input.Decision != "confirmed" && input.Decision != "dismissed" && input.Decision != "needs_review") ||
		len([]rune(input.Note)) > 500 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "无效的复核结果或备注过长"})
		return
	}
	principal, _ := CurrentPrincipal(c)
	err := database.Transaction(func(tx *gorm.DB) error {
		var job callquality.Job
		if err := tx.Where("call_id = ? AND enterprise_id = ? AND status = ?", row.ID, scope, callquality.Ready).First(&job).Error; err != nil {
			return err
		}
		if input.TranscriptRevision != job.TranscriptRevision {
			return errQualityRolesVersion
		}
		for _, finding := range job.Findings {
			if finding.RuleID == input.RuleID && (finding.Result == "suspected" || finding.Result == "needs_review") {
				return tx.Create(&callquality.Review{CallID: row.ID, RuleID: input.RuleID, Decision: input.Decision, TranscriptRevision: job.TranscriptRevision,
					Note: strings.TrimSpace(input.Note), Reviewer: principal.UserID}).Error
			}
		}
		return gorm.ErrRecordNotFound
	})
	if err != nil {
		qualityError(c, err)
		return
	}
	c.Status(http.StatusCreated)
}

func (s *Server) listQualityRules(c *gin.Context) {
	database, scope, ok := s.qualityScope(c)
	if !ok {
		return
	}
	rows := make([]callquality.Rule, 0)
	if err := database.Where("scope IN ?", qualityRuleScopes(scope)).Order("name, id").Find(&rows).Error; err != nil {
		qualityError(c, err)
		return
	}
	type userOption struct {
		ID       string `json:"id"`
		Username string `json:"username"`
	}
	users := make([]userOption, 0)
	if err := qualityRuleUsers(database, scope).Select("id", "username").Order("username, id").Find(&users).Error; err != nil {
		qualityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"rules": rows, "users": users, "semantic_available": s.callQuality.DeepSeek.Available()})
}

func qualityRuleScopes(scope string) []string {
	if strings.HasPrefix(scope, "user:") {
		return []string{callquality.PlatformRuleScope, scope}
	}
	return []string{scope}
}

func qualityRuleUsers(database *gorm.DB, scope string) *gorm.DB {
	query := database.Model(&identity.User{}).Where("disabled_at IS NULL")
	if !strings.HasPrefix(scope, "user:") {
		query = query.Where("enterprise_id = ?", scope)
	}
	return query
}

func (s *Server) saveQualityRule(c *gin.Context) {
	database, scope, ok := s.qualityScope(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	var input callquality.Rule
	if c.ShouldBindJSON(&input) != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": callquality.ErrRule.Error()})
		return
	}
	if err := input.Validate(); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	scopes := qualityRuleScopes(scope)
	input.Scope = scopes[0]
	limit := errors.New("最多配置 50 条规则，可停用或编辑已有规则")
	err := database.Transaction(func(tx *gorm.DB) error {
		var existing callquality.Rule
		if input.ID != "" {
			if err := tx.Where("id = ? AND scope IN ?", input.ID, scopes).First(&existing).Error; err != nil {
				return err
			}
			if existing.Version != input.Version {
				return errQualityRuleVersion
			}
		}
		var eligible int64
		if err := qualityRuleUsers(tx, scope).Where("id IN ?", input.UserIDs).Count(&eligible).Error; err != nil {
			return err
		}
		if eligible != int64(len(input.UserIDs)) {
			return callquality.ErrRuleUsers
		}
		if input.ID == "" {
			var count int64
			if err := tx.Model(&callquality.Rule{}).Where("scope IN ?", scopes).Count(&count).Error; err != nil {
				return err
			}
			if count >= 50 {
				return limit
			}
			input.ID, input.Version = uuid.NewString(), 1
			return tx.Create(&input).Error
		}
		input.Version++
		result := tx.Model(&callquality.Rule{}).Where("id = ? AND scope = ? AND version = ?", input.ID, existing.Scope, existing.Version).
			Select("scope", "name", "kind", "direction", "window", "phrases", "exclusions", "user_ids", "enabled", "semantic", "version").Updates(&input)
		if result.Error == nil && result.RowsAffected == 0 {
			return errQualityRuleVersion
		}
		return result.Error
	})
	if errors.Is(err, limit) || errors.Is(err, callquality.ErrRuleUsers) {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return
	}
	if err != nil {
		qualityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"rule": input})
}

func (s *Server) qualityEnterpriseAccess(c *gin.Context) {
	database, _, ok := s.qualityScope(c)
	if !ok {
		return
	}
	type view struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Enabled bool   `json:"enabled"`
	}
	rows := make([]view, 0)
	err := database.Table("enterprises AS e").Select("e.id, e.name, COALESCE(a.enabled, false) AS enabled").
		Joins("LEFT JOIN call_quality_enterprise_access AS a ON a.enterprise_id = e.id").Order("e.name, e.id").Find(&rows).Error
	if err != nil {
		qualityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"enterprises": rows})
}

func (s *Server) setQualityEnterpriseAccess(c *gin.Context) {
	database, _, ok := s.qualityScope(c)
	if !ok {
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1024)
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if c.ShouldBindJSON(&input) != nil || input.Enabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "无效的企业质检授权"})
		return
	}
	err := database.Transaction(func(tx *gorm.DB) error {
		var enterprise identity.Enterprise
		if err := tx.Where("id = ?", c.Param("id")).First(&enterprise).Error; err != nil {
			return err
		}
		row := callquality.EnterpriseAccess{EnterpriseID: enterprise.ID, Enabled: *input.Enabled}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "enterprise_id"}}, DoUpdates: clause.AssignmentColumns([]string{"enabled"})}).Create(&row).Error
	})
	if err != nil {
		qualityError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

var errQualityRuleVersion = errors.New("规则已更新，请刷新后重试")
var errQualityRolesVersion = errors.New("转写内容或处理状态已变化，请刷新后重试")

func qualityError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"message": "质检通话或规则不存在"})
	case errors.Is(err, errQualityRuleVersion), errors.Is(err, errQualityRolesVersion):
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
	default:
		c.JSON(http.StatusInternalServerError, gin.H{"message": "质检数据暂时不可用"})
	}
}

func StartLocalCallQuality(server *Server, directory string, whisper callquality.Whisper) {
	if db.DB != nil {
		server.StartCallQuality(callquality.Worker{DB: db.DB, Directory: directory, Whisper: whisper, DeepSeek: callquality.LocalDeepSeek(),
			TerminalTranscription: server.networkTerminals != nil, CenterOnly: server.terminalCenterOnly,
			Schedule: callquality.NewSchedule(server.qualityCallOccupancy)})
	}
}
