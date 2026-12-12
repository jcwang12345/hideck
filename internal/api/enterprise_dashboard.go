package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/callquality"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

var errEnterpriseDashboardForbidden = errors.New("enterprise dashboard forbidden")

const unassignedEnterpriseDepartment = "unassigned"
const enterpriseConnectedSeconds = "CASE WHEN c.answered_at IS NOT NULL THEN c.duration_seconds ELSE 0 END"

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
	DepartmentID   string                  `json:"department_id,omitempty"`
	Disabled       bool                    `json:"disabled"`
	EnterpriseCallStats
	EnterpriseTaskStats
	EnterpriseQualityStats
}

type EnterpriseAnswerStats struct {
	Calls    int64 `json:"calls"`
	Answered int64 `json:"answered"`
}

type enterpriseDashboardDay struct {
	Date string `json:"date"`
	EnterpriseAnswerStats
}

type enterpriseDashboardTrend struct {
	Daily    []enterpriseDashboardDay `json:"daily"`
	Previous EnterpriseAnswerStats    `json:"previous"`
}

type enterpriseCallFilter struct {
	direction    string
	durationGT10 bool
}

func enterpriseActivityFilter(c *gin.Context) (start, end time.Time, filter enterpriseCallFilter, ok bool) {
	zone := time.FixedZone("Asia/Shanghai", 8*60*60)
	from := c.DefaultQuery("from", time.Now().In(zone).Format(time.DateOnly))
	to := c.DefaultQuery("to", from)
	start, startErr := time.ParseInLocation(time.DateOnly, from, zone)
	end, endErr := time.ParseInLocation(time.DateOnly, to, zone)
	filter = enterpriseCallFilter{
		direction:    c.Query("direction"),
		durationGT10: c.Query("duration_gt_10") == "true",
	}
	if startErr != nil || endErr != nil || end.Before(start) || end.After(start.AddDate(0, 0, 92)) ||
		(filter.direction != "" && filter.direction != "inbound" && filter.direction != "outbound") {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择有效的日期范围（最多 93 天）和通话方向"})
		return start, end, filter, false
	}
	return start, end, filter, true
}

func verifyEnterpriseDashboardManager(tx *gorm.DB, manager identity.Principal) error {
	var managerCount int64
	if err := tx.Model(&identity.User{}).Where("id = ? AND role = ? AND enterprise_id = ? AND enterprise_role = ? AND disabled_at IS NULL",
		manager.UserID, identity.RoleMember, manager.EnterpriseID, identity.EnterpriseAdmin).Count(&managerCount).Error; err != nil {
		return err
	}
	if managerCount != 1 {
		return errEnterpriseDashboardForbidden
	}
	return nil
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
	start, end, filter, ok := enterpriseActivityFilter(c)
	if !ok {
		return
	}
	from, to := start.Format(time.DateOnly), end.Format(time.DateOnly)
	until := end.AddDate(0, 0, 1).UTC()
	rows := make([]enterpriseDashboardRow, 0)
	departments := make([]identity.Department, 0)
	departmentID := c.Query("department_id")
	var trend enterpriseDashboardTrend
	qualityEnabled := false
	err := db.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if err := verifyEnterpriseDashboardManager(tx, manager); err != nil {
			return err
		}
		if err := tx.Where("enterprise_id = ?", manager.EnterpriseID).Order("name_key, id").Find(&departments).Error; err != nil {
			return err
		}
		if departmentID != "" && departmentID != unassignedEnterpriseDepartment {
			found := false
			for _, department := range departments {
				if department.ID == departmentID {
					found = true
					break
				}
			}
			if !found {
				return identity.ErrDepartmentNotFound
			}
		}
		users := tx.Table("users AS u").
			Select("u.id, u.username, u.enterprise_role, u.department_id, u.disabled_at IS NOT NULL AS disabled").
			Where("u.enterprise_id = ? AND u.role = ?", manager.EnterpriseID, identity.RoleMember)
		if err := scopeEnterpriseDepartment(users, manager.EnterpriseID, departmentID).
			Order("u.username_normalized, u.id").Scan(&rows).Error; err != nil {
			return err
		}
		byID := make(map[string]*enterpriseDashboardRow, len(rows))
		for index := range rows {
			byID[rows[index].ID] = &rows[index]
		}
		if err := aggregateEnterpriseActivity(tx, manager.EnterpriseID, departmentID, from, to, start.UTC(), until, filter, byID); err != nil {
			return err
		}
		var err error
		trend, err = aggregateEnterpriseTrend(tx, manager.EnterpriseID, departmentID, start, end, filter)
		if err != nil {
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
		return s.aggregateEnterpriseQuality(tx, manager.EnterpriseID, departmentID, start.UTC(), until, filter, byID)
	})
	if errors.Is(err, errEnterpriseDashboardForbidden) {
		abortAuthorization(c, http.StatusForbidden, "forbidden", "当前账号无权查看该企业统计")
		return
	}
	if errors.Is(err, identity.ErrDepartmentNotFound) {
		writeIdentityError(c, err)
		return
	}
	if err != nil {
		logger.Error("读取企业统计失败", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"message": "读取企业统计失败"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"employees": rows, "departments": departments, "quality_enabled": qualityEnabled, "trend": trend})
}

func scopeEnterpriseDepartment(query *gorm.DB, enterpriseID, departmentID string) *gorm.DB {
	switch departmentID {
	case "":
		return query
	case unassignedEnterpriseDepartment:
		return query.Where("u.department_id = ''")
	default:
		return query.Where(`u.department_id IN (
			WITH RECURSIVE branch(id) AS (
				SELECT id FROM enterprise_departments WHERE enterprise_id = ? AND id = ?
				UNION
				SELECT child.id FROM enterprise_departments AS child JOIN branch ON child.parent_id = branch.id
				WHERE child.enterprise_id = ?
			)
			SELECT id FROM branch
		)`, enterpriseID, departmentID, enterpriseID)
	}
}

func enterpriseActivityCalls(query *gorm.DB, enterpriseID string, start, until time.Time, filter enterpriseCallFilter) *gorm.DB {
	return enterpriseCallHistory(query, enterpriseID, start, until, filter).
		Where("COALESCE(c.outcome_kind, '') <> ?", phone.OutcomeNotPlaced)
}

func enterpriseCallHistory(query *gorm.DB, enterpriseID string, start, until time.Time, filter enterpriseCallFilter) *gorm.DB {
	query = query.Where("u.enterprise_id = ? AND u.role = ?", enterpriseID, identity.RoleMember).
		Where("u.enterprise_joined_at IS NULL OR c.started_at >= u.enterprise_joined_at").
		Where("c.started_at >= ? AND c.started_at < ? AND c.ended_at IS NOT NULL", start, until)
	if filter.direction != "" {
		query = query.Where("c.direction = ?", filter.direction)
	}
	if filter.durationGT10 {
		query = query.Where("c.answered_at IS NOT NULL AND c.duration_seconds > 10")
	}
	return query
}

func aggregateEnterpriseTrend(tx *gorm.DB, enterpriseID, departmentID string, start, end time.Time, filter enterpriseCallFilter) (enterpriseDashboardTrend, error) {
	days := int(end.Sub(start)/(24*time.Hour)) + 1
	previousStart := start.AddDate(0, 0, -days)
	previousDate := previousStart.Format(time.DateOnly)
	until := end.AddDate(0, 0, 1)
	var counts []enterpriseDashboardDay
	query := scopeEnterpriseDepartment(tx.Table("voice_call_records AS c").
		Joins("JOIN users AS u ON u.id = c.user_id"), enterpriseID, departmentID)
	// Match the Beijing date boundaries used by the dashboard filters.
	const day = "date(c.started_at, '+8 hours')"
	if err := enterpriseActivityCalls(query, enterpriseID, previousStart.UTC(), until.UTC(), filter).
		Select(day + " AS date, COUNT(*) AS calls, COUNT(c.answered_at) AS answered").
		Group(day).Scan(&counts).Error; err != nil {
		return enterpriseDashboardTrend{}, err
	}

	result := enterpriseDashboardTrend{Daily: make([]enterpriseDashboardDay, days)}
	indexByDate := make(map[string]int, days)
	for index := range result.Daily {
		date := start.AddDate(0, 0, index).Format(time.DateOnly)
		result.Daily[index].Date = date
		indexByDate[date] = index
	}
	for _, count := range counts {
		if index, ok := indexByDate[count.Date]; ok {
			result.Daily[index] = count
		} else if count.Date >= previousDate && count.Date < result.Daily[0].Date {
			result.Previous.Calls += count.Calls
			result.Previous.Answered += count.Answered
		}
	}
	return result, nil
}

func aggregateEnterpriseActivity(tx *gorm.DB, enterpriseID, departmentID, from, to string, start, until time.Time, filter enterpriseCallFilter, byID map[string]*enterpriseDashboardRow) error {
	var calls []struct {
		UserID string
		EnterpriseCallStats
	}
	query := scopeEnterpriseDepartment(tx.Table("voice_call_records AS c").
		Joins("JOIN users AS u ON u.id = c.user_id"), enterpriseID, departmentID)
	if err := enterpriseActivityCalls(query, enterpriseID, start, until, filter).
		Select(`c.user_id, COUNT(*) AS calls, COUNT(c.answered_at) AS answered,
			COUNT(*) - COUNT(c.answered_at) AS unanswered,
			SUM(` + enterpriseConnectedSeconds + `) AS connected_seconds`).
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
	taskQuery := scopeEnterpriseDepartment(tx.Table("call_task_items AS task").
		Joins("JOIN users AS u ON u.id = task.user_id AND u.enterprise_id = task.enterprise_id"), enterpriseID, departmentID)
	if err := taskQuery.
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

func (s *Server) aggregateEnterpriseQuality(tx *gorm.DB, enterpriseID, departmentID string, start, until time.Time, filter enterpriseCallFilter, byID map[string]*enterpriseDashboardRow) error {
	var stats []struct {
		UserID string
		EnterpriseQualityStats
	}
	fields := `c.user_id, COUNT(*) AS quality_calls,
		SUM(CASE WHEN q.status = ? THEN 1 ELSE 0 END) AS quality_ready,
		SUM(CASE WHEN q.status = ? AND ` + pendingQualityFinding + ` THEN 1 ELSE 0 END) AS quality_pending,
		SUM(CASE WHEN q.status = ? AND EXISTS (SELECT 1 FROM json_each(q.findings) AS f
			WHERE ` + effectiveQualityReview + ` = 'confirmed') THEN 1 ELSE 0 END) AS quality_confirmed`
	query := scopeEnterpriseDepartment(s.qualityCalls(tx, enterpriseID), enterpriseID, departmentID)
	if err := enterpriseActivityCalls(query, enterpriseID, start, until, filter).
		Select(fields, callquality.Ready, callquality.Ready, callquality.Ready).Group("c.user_id").Scan(&stats).Error; err != nil {
		return err
	}
	for _, row := range stats {
		byID[row.UserID].EnterpriseQualityStats = row.EnterpriseQualityStats
	}
	return nil
}
