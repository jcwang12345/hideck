package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/calltasks"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

func (s *Server) registerCallTaskRoutes(api *gin.RouterGroup) {
	api.GET("/call-tasks", s.listCallTasks)
	api.PATCH("/call-tasks/:id/note", s.updateCallTaskNote)
	api.POST("/call-tasks/import", s.importCallTasksWorkbook)
	api.POST("/call-tasks/import-key", s.manageCallTaskKey)
	api.DELETE("/call-tasks/import-key", s.manageCallTaskKey)
}

func callTaskAssignee(c *gin.Context, target string) (identity.Principal, string) {
	principal, _ := CurrentPrincipal(c)
	if target = strings.TrimSpace(target); target == "" {
		target = principal.UserID
	}
	return principal, target
}

func respondCallTaskError(c *gin.Context, err error) {
	status, code, message := http.StatusInternalServerError, "call_task_unavailable", "呼叫任务服务暂不可用"
	switch {
	case errors.Is(err, calltasks.ErrDenied):
		status, code, message = http.StatusForbidden, "call_task_forbidden", err.Error()
	case errors.Is(err, calltasks.ErrKey):
		status, code, message = http.StatusUnauthorized, "invalid_import_key", err.Error()
	case errors.Is(err, calltasks.ErrInvalid):
		status, code, message = http.StatusBadRequest, "invalid_call_task", err.Error()
	case errors.Is(err, calltasks.ErrConflict), errors.Is(err, calltasks.ErrAlreadyDialed):
		status, code, message = http.StatusConflict, "call_task_conflict", err.Error()
	case errors.Is(err, gorm.ErrInvalidDB):
		status = http.StatusServiceUnavailable
	default:
		logger.Error("呼叫任务请求失败", "err", err)
	}
	c.JSON(status, gin.H{"code": code, "message": message})
}

func (s *Server) updateCallTaskNote(c *gin.Context) {
	if db.DB == nil {
		respondCallTaskError(c, gorm.ErrInvalidDB)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	var input struct {
		Note *string `json:"note"`
	}
	if c.ShouldBindJSON(&input) != nil || input.Note == nil {
		respondCallTaskError(c, calltasks.ErrInvalid)
		return
	}
	principal, _ := CurrentPrincipal(c)
	note, err := calltasks.UpdateNote(c.Request.Context(), db.DB, principal.UserID, c.Param("id"), *input.Note)
	if err != nil {
		respondCallTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"note": note})
}

func (s *Server) listCallTasks(c *gin.Context) {
	if db.DB == nil {
		respondCallTaskError(c, gorm.ErrInvalidDB)
		return
	}
	date, err := calltasks.ParseDate(c.Query("date"))
	if err != nil {
		respondCallTaskError(c, err)
		return
	}
	offset, err := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if err != nil || offset < 0 {
		respondCallTaskError(c, calltasks.ErrInvalid)
		return
	}
	principal, user := callTaskAssignee(c, c.Query("user_id"))
	rows, more, err := calltasks.List(c.Request.Context(), db.DB, principal, user, date, c.Query("status"), offset, 100)
	if err != nil {
		respondCallTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"date": date, "items": rows, "has_more": more})
}

func (s *Server) importCallTasksWorkbook(c *gin.Context) {
	if db.DB == nil {
		respondCallTaskError(c, gorm.ErrInvalidDB)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, calltasks.MaxWorkbookBytes+(64<<10))
	if err := c.Request.ParseMultipartForm(calltasks.MaxWorkbookBytes); err != nil {
		respondCallTaskError(c, calltasks.ErrInvalid)
		return
	}
	defer c.Request.MultipartForm.RemoveAll()
	file, _, err := c.Request.FormFile("file")
	if err != nil {
		respondCallTaskError(c, calltasks.ErrInvalid)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, calltasks.MaxWorkbookBytes+1))
	if err != nil {
		respondCallTaskError(c, calltasks.ErrInvalid)
		return
	}
	rows, err := calltasks.ReadWorkbook(data)
	if err != nil {
		respondCallTaskError(c, err)
		return
	}
	date, err := calltasks.ParseDate(c.PostForm("date"))
	if err != nil {
		respondCallTaskError(c, err)
		return
	}
	principal, user := callTaskAssignee(c, c.PostForm("user_id"))
	result, err := calltasks.Import(c.Request.Context(), db.DB, principal, user, "", date, rows)
	if err != nil {
		respondCallTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (s *Server) manageCallTaskKey(c *gin.Context) {
	if db.DB == nil {
		respondCallTaskError(c, gorm.ErrInvalidDB)
		return
	}
	principal, user := callTaskAssignee(c, c.Query("user_id"))
	rotate := c.Request.Method == http.MethodPost
	key, err := calltasks.ChangeKey(c.Request.Context(), db.DB, principal, user, rotate)
	if err != nil {
		respondCallTaskError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	if rotate {
		c.JSON(http.StatusCreated, gin.H{"key": key})
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) importIntegrationCallTasks(c *gin.Context) {
	if db.DB == nil {
		respondCallTaskError(c, gorm.ErrInvalidDB)
		return
	}
	key := bearerToken(c.GetHeader("Authorization"))
	if len(key) != 48 || !strings.HasPrefix(key, "skct_") {
		respondCallTaskError(c, calltasks.ErrKey)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	var input struct {
		Date  string          `json:"date"`
		Items []calltasks.Row `json:"items"`
	}
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); err != nil || decoder.Decode(new(any)) != io.EOF {
		respondCallTaskError(c, calltasks.ErrInvalid)
		return
	}
	date, err := calltasks.ParseDate(input.Date)
	if err != nil {
		respondCallTaskError(c, err)
		return
	}
	result, err := calltasks.Import(c.Request.Context(), db.DB, identity.Principal{}, "", key, date, input.Items)
	if err != nil {
		respondCallTaskError(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
