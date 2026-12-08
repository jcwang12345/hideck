package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

var errEnterpriseDashboardForbidden = errors.New("enterprise dashboard forbidden")

type EnterpriseCallStats struct {
	Calls            int64 `json:"calls"`
	Answered         int64 `json:"answered"`
	Unanswered       int64 `json:"unanswered"`
	ConnectedSeconds int64 `json:"connected_seconds"`
}

type EnterpriseTaskStats struct {
	Tasks       int64 `json:"tasks"`
	TasksDialed int64 `json:"tasks_dialed"`
}

type EnterpriseQualityStats struct {
	QualityCalls     int64 `json:"quality_calls"`
	QualityReady     int64 `json:"quality_ready"`
	QualityPending   int64 `json:"quality_pending"`
	QualityConfirmed int64 `json:"quality_confirmed"`
}

type enterpriseDashboardRow struct {
	ID             string                  `json:"user_id"`
	Username       string                  `json:"username"`
	EnterpriseRole identity.EnterpriseRole `json:"enterprise_role"`
	Disabled       bool                    `json:"disabled"`
	EnterpriseCallStats
	EnterpriseTaskStats
	EnterpriseQualityStats
}

func (s *Server) enterpriseDashboard(c *gin.Context) {
	manager, ok := enterpriseManager(c)
	if !ok {
		return
	}
	if db.DB == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "企业统计暂不可用"})
		return
	}
	zone := time.FixedZone("Asia/Shanghai", 8*60*60)
	from := c.DefaultQuery("from", time.Now().In(zone).Format(time.DateOnly))
	to := c.DefaultQuery("to", from)
	start, startErr := time.ParseInLocation(time.DateOnly, from, zone)
	end, endErr := time.ParseInLocation(time.DateOnly, to, zone)
	direction := c.Query("direction")
	if startErr != nil || endErr != nil || end.Before(start) || end.After(start.AddDate(0, 0, 92)) ||
		(direction != "" && direction != "inbound" && direction != "outbound") {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择有效的日期范围（最多 93 天）和通话方向"})
		return
	}
	until := end.AddDate(0, 0, 1).UTC()
	rows := make([]enterpriseDashboardRow, 0)
	qualityEnabled := false
	err := db.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		var managerCount int64
		if err := tx.Model(&identity.User{}).Where("id = ? AND role = ? AND enterprise_id = ? AND enterprise_role = ? AND disabled_at IS NULL",
			manager.UserID, identity.RoleMember, manager.EnterpriseID, identity.EnterpriseAdmin).Count(&managerCount).Error; err != nil {
			return err
		}
		if managerCount != 1 {
			return errEnterpriseDashboardForbidden
		}
		if err := tx.Model(&identity.User{}).Select("id, username, enterprise_role, disabled_at IS NOT NULL AS disabled").
			Where("enterprise_id = ? AND role = ?", manager.EnterpriseID, identity.RoleMember).
			Order("username_normalized, id").Scan(&rows).Error; err != nil {
			return err
		}
		byID := make(map[string]*enterpriseDashboardRow, len(rows))
		for index := range rows {
			byID[rows[index].ID] = &rows[index]
		}
		if err := aggregateEnterpriseActivity(tx, manager.EnterpriseID, from, to, start.UTC(), until, direction, byID); err != nil {
			return err
		}
		if s.callQuality == nil {
			return nil
		}
		var count int64
		if err := tx.Model(&callquality.EnterpriseAccess{}).Where("enterprise_id = ? AND enabled = ?", manager.EnterpriseID, true).Count(&count).Error; err != nil {
			return err
		}
		qualityEnabled = count == 1
		if !qualityEnabled {
			return nil
		}
		return s.aggregateEnterpriseQuality(tx, manager.EnterpriseID, start.UTC(), until, direction, byID)
	})
	if errors.Is(err, errEnterpriseDashboardForbidden) {
		abortAuthorization(c, http.StatusForbidden, "forbidden", "当前账号无权查看该企业统计")
		return
	}
	if err != nil {
		logger.Error("读取企业统计失败", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"message": "读取企业统计失败"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"employees": rows, "quality_enabled": qualityEnabled})
}

func enterpriseActivityCalls(query *gorm.DB, enterpriseID string, start, until time.Time, direction string) *gorm.DB {
	query = query.Where("u.enterprise_id = ? AND u.role = ?", enterpriseID, identity.RoleMember).
		Where("u.enterprise_joined_at IS NULL OR c.started_at >= u.enterprise_joined_at").
		Where("c.started_at >= ? AND c.started_at < ? AND c.ended_at IS NOT NULL", start, until)
	if direction != "" {
		query = query.Where("c.direction = ?", direction)
	}
	return query
}

func aggregateEnterpriseActivity(tx *gorm.DB, enterpriseID, from, to string, start, until time.Time, direction string, byID map[string]*enterpriseDashboardRow) error {
	var calls []struct {
		UserID string
		EnterpriseCallStats
	}
	query := tx.Table("voice_call_records AS c").Joins("JOIN users AS u ON u.id = c.user_id")
	if err := enterpriseActivityCalls(query, enterpriseID, start, until, direction).
		Select(`c.user_id, COUNT(*) AS calls, COUNT(c.answered_at) AS answered,
			COUNT(*) - COUNT(c.answered_at) AS unanswered,
			SUM(CASE WHEN c.answered_at IS NOT NULL THEN c.duration_seconds ELSE 0 END) AS connected_seconds`).
		Group("c.user_id").Scan(&calls).Error; err != nil {
		return err
	}
	for _, row := range calls {
		byID[row.UserID].EnterpriseCallStats = row.EnterpriseCallStats
	}
	var tasks []struct {
		UserID string
		EnterpriseTaskStats
	}
	if err := tx.Table("call_task_items AS task").Joins("JOIN users AS u ON u.id = task.user_id AND u.enterprise_id = task.enterprise_id").
		Where("u.enterprise_id = ? AND u.role = ? AND task.date >= ? AND task.date <= ?", enterpriseID, identity.RoleMember, from, to).
		Where("u.enterprise_joined_at IS NULL OR task.created_at >= u.enterprise_joined_at").
		Select("task.user_id, COUNT(*) AS tasks, COUNT(task.attempted_at) AS tasks_dialed").
		Group("task.user_id").Scan(&tasks).Error; err != nil {
		return err
	}
	for _, row := range tasks {
		byID[row.UserID].EnterpriseTaskStats = row.EnterpriseTaskStats
	}
	return nil
}

func (s *Server) aggregateEnterpriseQuality(tx *gorm.DB, enterpriseID string, start, until time.Time, direction string, byID map[string]*enterpriseDashboardRow) error {
	var stats []struct {
		UserID string
		EnterpriseQualityStats
	}
	fields := `c.user_id, COUNT(*) AS quality_calls,
		SUM(CASE WHEN q.status = ? THEN 1 ELSE 0 END) AS quality_ready,
		SUM(CASE WHEN q.status = ? AND ` + pendingQualityFinding + ` THEN 1 ELSE 0 END) AS quality_pending,
		SUM(CASE WHEN q.status = ? AND EXISTS (SELECT 1 FROM json_each(q.findings) AS f
			WHERE ` + effectiveQualityReview + ` = 'confirmed') THEN 1 ELSE 0 END) AS quality_confirmed`
	if err := enterpriseActivityCalls(s.qualityCalls(tx, enterpriseID), enterpriseID, start, until, direction).
		Select(fields, callquality.Ready, callquality.Ready, callquality.Ready).Group("c.user_id").Scan(&stats).Error; err != nil {
		return err
	}
	for _, row := range stats {
		byID[row.UserID].EnterpriseQualityStats = row.EnterpriseQualityStats
	}
	return nil
}
