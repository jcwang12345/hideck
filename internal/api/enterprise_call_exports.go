package api

import (
	"archive/zip"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

type enterpriseExportCall struct {
	Call          enterpriseEmployeeCall `gorm:"embedded"`
	ID            uint64
	Username      string
	Department    string
	RecordingName string
	ArchivePath   string `gorm:"-"`
}

func enterpriseExportCalls(c *gin.Context, recordingsOnly bool) ([]enterpriseExportCall, time.Time, time.Time, bool) {
	manager, ok := enterpriseManager(c)
	if !ok {
		return nil, time.Time{}, time.Time{}, false
	}
	if db.DB == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "通话记录暂不可用"})
		return nil, time.Time{}, time.Time{}, false
	}
	start, end, filter, ok := enterpriseActivityFilter(c)
	if !ok {
		return nil, start, end, false
	}
	departmentID := c.Query("department_id")
	requestedUsers := make(map[string]struct{})
	for _, id := range c.QueryArray("user_id") {
		if id = strings.TrimSpace(id); id != "" {
			requestedUsers[id] = struct{}{}
		}
	}
	userIDs := slices.Collect(maps.Keys(requestedUsers))
	var rows []enterpriseExportCall
	err := db.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		if err := verifyEnterpriseDashboardManager(tx, manager); err != nil {
			return err
		}
		if departmentID != "" && departmentID != unassignedEnterpriseDepartment {
			var department identity.Department
			err := tx.Select("id").Where("id = ? AND enterprise_id = ?", departmentID, manager.EnterpriseID).Take(&department).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return identity.ErrDepartmentNotFound
			}
			if err != nil {
				return err
			}
		}
		if len(userIDs) != 0 {
			var count int64
			users := tx.Table("users AS u").Where("u.enterprise_id = ? AND u.role = ? AND u.id IN ?", manager.EnterpriseID, identity.RoleMember, userIDs)
			if err := scopeEnterpriseDepartment(users, manager.EnterpriseID, departmentID).Count(&count).Error; err != nil {
				return err
			}
			if count != int64(len(userIDs)) {
				return gorm.ErrRecordNotFound
			}
		}
		query := tx.Table("voice_call_records AS c").
			Joins("JOIN users AS u ON u.id = c.user_id").
			Joins("LEFT JOIN enterprise_departments AS d ON d.id = u.department_id AND d.enterprise_id = u.enterprise_id")
		query = enterpriseCallHistory(query, manager.EnterpriseID, start.UTC(), end.AddDate(0, 0, 1).UTC(), filter)
		query = scopeEnterpriseDepartment(query, manager.EnterpriseID, departmentID)
		if len(userIDs) != 0 {
			query = query.Where("c.user_id IN ?", userIDs)
		}
		if recordingsOnly {
			query = query.Where("c.recording_name <> ''")
		}
		return query.Select(`c.id, u.username, COALESCE(d.name, '') AS department,
			c.call_id, c.direction, c.peer, c.source_number, c.status, c.outcome_kind, c.started_at,
			c.answered_at IS NOT NULL AS answered, ` + enterpriseConnectedSeconds + ` AS duration_seconds, c.recording_name`).
			Order("c.started_at DESC, c.id DESC").Scan(&rows).Error
	})
	switch {
	case errors.Is(err, errEnterpriseDashboardForbidden):
		abortAuthorization(c, http.StatusForbidden, "forbidden", "当前账号无权下载该企业的通话数据")
	case errors.Is(err, identity.ErrDepartmentNotFound):
		writeIdentityError(c, err)
	case errors.Is(err, gorm.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, gin.H{"message": "所选员工不在当前企业或部门范围内"})
	case err != nil:
		logger.Error("读取企业通话导出数据失败", "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"message": "读取企业通话数据失败"})
	default:
		return rows, start, end, true
	}
	return nil, start, end, false
}

func (s *Server) exportEnterpriseCallRecords(c *gin.Context) {
	rows, start, end, ok := enterpriseExportCalls(c, false)
	if !ok {
		return
	}
	setEnterpriseCallDownload(c, "text/csv; charset=utf-8", "call-records", "csv", start, end)
	if err := writeEnterpriseCallCSV(c.Writer, rows, start.Location(), false); err != nil && c.Request.Context().Err() == nil {
		logger.Warn("写入企业通话记录下载失败", "err", err)
	}
}

func (s *Server) exportEnterpriseRecordings(c *gin.Context) {
	rows, start, end, ok := enterpriseExportCalls(c, true)
	if !ok {
		return
	}
	if len(rows) == 0 {
		c.JSON(http.StatusNotFound, gin.H{"message": "所选范围暂无可下载的录音"})
		return
	}
	if s.voiceRecordingDirectory == "" {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "通话录音目录未配置"})
		return
	}
	root, err := os.OpenRoot(s.voiceRecordingDirectory)
	if err != nil {
		logger.Warn("打开企业录音目录失败", "err", err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "通话录音目录暂不可用"})
		return
	}
	defer root.Close()

	var archive *zip.Writer
	for index := range rows {
		if c.Request.Context().Err() != nil {
			return
		}
		row := &rows[index]
		if !validVoiceRecordingName(row.RecordingName) {
			continue
		}
		file, err := root.Open(row.RecordingName)
		if err != nil {
			continue
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			_ = file.Close()
			continue
		}
		if archive == nil {
			setEnterpriseCallDownload(c, "application/zip", "recordings", "zip", start, end)
			archive = zip.NewWriter(c.Writer)
		}
		path := fmt.Sprintf("recordings/%d_%s", row.ID, row.RecordingName)
		entry, err := archive.CreateHeader(&zip.FileHeader{Name: path, Method: zip.Store})
		if err == nil {
			_, err = io.Copy(entry, file)
		}
		_ = file.Close()
		if err != nil {
			if c.Request.Context().Err() == nil {
				logger.Warn("写入企业通话录音下载失败", "err", err)
			}
			return
		}
		row.ArchivePath = path
	}
	if archive == nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "所选范围的录音文件已不存在或不可读取"})
		return
	}
	index, err := archive.Create("recordings.csv")
	if err == nil {
		err = writeEnterpriseCallCSV(index, rows, start.Location(), true)
	}
	if err == nil {
		err = archive.Close()
	}
	if err != nil && c.Request.Context().Err() == nil {
		logger.Warn("写入企业录音压缩包清单失败", "err", err)
	}
}

func setEnterpriseCallDownload(c *gin.Context, contentType, kind, extension string, start, end time.Time) {
	name := "sky-card-" + kind + "-" + start.Format(time.DateOnly) + "_" + end.Format(time.DateOnly) + "." + extension
	c.Header("Content-Type", contentType)
	c.Header("Content-Disposition", `attachment; filename="`+name+`"`)
	c.Header("Cache-Control", "private, no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	if err := http.NewResponseController(c.Writer).SetWriteDeadline(time.Now().Add(20 * time.Minute)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		logger.Warn("设置企业通话下载超时失败", "err", err)
	}
}

func writeEnterpriseCallCSV(output io.Writer, rows []enterpriseExportCall, zone *time.Location, manifest bool) error {
	if _, err := io.WriteString(output, "\uFEFF"); err != nil {
		return err
	}
	writer := csv.NewWriter(output)
	writer.UseCRLF = true
	header := []string{"通话 ID", "员工", "部门", "时间（北京时间）", "通话方向", "本机号码", "对方号码", "状态", "接通时长（秒）", "录音"}
	if manifest {
		header = append(header, "录音文件")
	}
	if err := writer.Write(header); err != nil {
		return err
	}
	for _, row := range rows {
		call := row.Call
		direction := call.Direction
		switch direction {
		case "inbound":
			direction = "呼入"
		case "outbound":
			direction = "呼出"
		}
		status := enterpriseExportCallStatus(call)
		recording := "无"
		if manifest {
			recording = "文件不可用"
			if row.ArchivePath != "" {
				recording = "已打包"
			}
		} else if validVoiceRecordingName(row.RecordingName) {
			recording = "有记录"
		}
		cells := []string{
			safeBillingCSV(call.CallID), safeBillingCSV(row.Username), safeBillingCSV(row.Department),
			call.StartedAt.In(zone).Format(time.DateTime), safeBillingCSV(direction),
			safeBillingCSV(call.SourceNumber), safeBillingCSV(call.Peer), safeBillingCSV(status),
			strconv.FormatInt(call.DurationSeconds, 10), recording,
		}
		if manifest {
			cells = append(cells, row.ArchivePath)
		}
		if err := writer.Write(cells); err != nil {
			return err
		}
	}
	writer.Flush()
	return writer.Error()
}

func enterpriseExportCallStatus(row enterpriseEmployeeCall) string {
	if row.OutcomeKind == phone.OutcomeNotPlaced {
		return "未拨出"
	}
	switch row.Status {
	case phone.StatusCompleted:
		return "已完成"
	case phone.StatusMissed:
		return "未接"
	case phone.StatusRejected, phone.StatusDeclined:
		return "已拒接"
	case phone.StatusBusy:
		return "忙线"
	case phone.StatusFailed:
		if row.Answered {
			return "接通后中断"
		}
		return "失败"
	default:
		return row.Status
	}
}
