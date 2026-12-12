package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

type enterpriseEmployeeCall struct {
	CallID          string    `json:"call_id"`
	Direction       string    `json:"direction"`
	Peer            string    `json:"peer"`
	SourceNumber    string    `json:"source_number"`
	Status          string    `json:"status"`
	OutcomeKind     string    `json:"outcome_kind"`
	Answered        bool      `json:"answered"`
	StartedAt       time.Time `json:"started_at"`
	DurationSeconds int64     `json:"duration_seconds"`
}

func (s *Server) enterpriseEmployeeCallRecords(c *gin.Context) {
	manager, ok := enterpriseManager(c)
	if !ok {
		return
	}
	if db.DB == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "通话记录暂不可用"})
		return
	}
	start, end, filter, ok := enterpriseActivityFilter(c)
	if !ok {
		return
	}
	const pageSize = 50
	offset, err := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if err != nil || offset < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"message": "通话记录页码无效"})
		return
	}
	var employee identity.User
	records := make([]enterpriseEmployeeCall, 0)
	err = db.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if err := verifyEnterpriseDashboardManager(tx, manager); err != nil {
			return err
		}
		if err := tx.Select("id", "username").
			Where("id = ? AND enterprise_id = ? AND role = ?", c.Param("id"), manager.EnterpriseID, identity.RoleMember).
			Take(&employee).Error; err != nil {
			return err
		}
		query := tx.Table("voice_call_records AS c").Joins("JOIN users AS u ON u.id = c.user_id")
		return enterpriseCallHistory(query, manager.EnterpriseID, start.UTC(), end.AddDate(0, 0, 1).UTC(), filter).
			Where("c.user_id = ?", employee.ID).
			Select(`c.call_id, c.direction, c.peer, c.source_number, c.status, c.outcome_kind, c.started_at,
				c.answered_at IS NOT NULL AS answered, ` + enterpriseConnectedSeconds + ` AS duration_seconds`).
			Order("c.started_at DESC, c.id DESC").
			Offset(offset).Limit(pageSize + 1).Scan(&records).Error
	})
	switch {
	case errors.Is(err, errEnterpriseDashboardForbidden):
		abortAuthorization(c, http.StatusForbidden, "forbidden", "当前账号无权查看该企业的通话记录")
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"message": "未找到该企业员工"})
	case err != nil:
		logger.Error("读取员工通话记录失败", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"message": "读取员工通话记录失败"})
	default:
		hasMore := len(records) > pageSize
		c.JSON(http.StatusOK, gin.H{
			"username": employee.Username, "call_records": records[:min(len(records), pageSize)], "has_more": hasMore,
		})
	}
}
