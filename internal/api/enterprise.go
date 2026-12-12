package api

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/identity"
)

func (s *Server) registerEnterpriseRoutes(api *gin.RouterGroup) {
	admin := api.Group("/admin/enterprises", RequireRole(identity.RoleAdmin))
	admin.GET("", s.listEnterprises)
	admin.POST("", s.saveEnterprise)
	admin.PATCH("/:id", s.saveEnterprise)
	admin.DELETE("/:id", s.deleteEnterprise)
	admin.POST("/:id/departments", s.saveEnterpriseDepartment)
	admin.PATCH("/:id/departments/:department", s.saveEnterpriseDepartment)
	admin.DELETE("/:id/departments/:department", s.deleteEnterpriseDepartment)
	api.GET("/enterprise/users", s.listEnterpriseUsers)
	api.GET("/enterprise/users/:id/call-records", s.enterpriseEmployeeCallRecords)
	api.GET("/enterprise/call-records/export", s.exportEnterpriseCallRecords)
	api.GET("/enterprise/recordings/export", s.exportEnterpriseRecordings)
	api.GET("/enterprise/billing", s.enterpriseBilling)
	api.GET("/enterprise/dashboard", s.enterpriseDashboard)
}

func (s *Server) listEnterprises(c *gin.Context) {
	service, ok := s.requireIdentityService(c)
	if !ok {
		return
	}
	rows, err := service.Enterprises(c.Request.Context())
	if err != nil {
		writeIdentityError(c, err)
		return
	}
	departments, err := service.Departments(c.Request.Context())
	if err != nil {
		writeIdentityError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"enterprises": rows, "departments": departments})
}

func (s *Server) saveEnterpriseDepartment(c *gin.Context) {
	service, ok := s.requireIdentityService(c)
	if !ok {
		return
	}
	var request struct {
		Name     string `json:"name"`
		ParentID string `json:"parent_id"`
	}
	if c.ShouldBindJSON(&request) != nil {
		writeIdentityError(c, identity.ErrDepartmentInvalid)
		return
	}
	id := c.Param("department")
	row, err := service.SaveDepartment(c.Request.Context(), c.Param("id"), id, request.ParentID, request.Name)
	if err != nil {
		writeIdentityError(c, err)
		return
	}
	status := http.StatusOK
	if id == "" {
		status = http.StatusCreated
	}
	c.JSON(status, gin.H{"department": row})
}

func (s *Server) deleteEnterpriseDepartment(c *gin.Context) {
	service, ok := s.requireIdentityService(c)
	if !ok {
		return
	}
	if err := service.DeleteDepartment(c.Request.Context(), c.Param("id"), c.Param("department")); err != nil {
		writeIdentityError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) saveEnterprise(c *gin.Context) {
	service, ok := s.requireIdentityService(c)
	if !ok {
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	if c.ShouldBindJSON(&input) != nil {
		writeIdentityError(c, identity.ErrEnterpriseInvalid)
		return
	}
	id := c.Param("id")
	row, err := service.SaveEnterprise(c.Request.Context(), id, input.Name)
	if err != nil {
		writeIdentityError(c, err)
		return
	}
	status := http.StatusOK
	if id == "" {
		status = http.StatusCreated
	}
	c.JSON(status, gin.H{"enterprise": row})
}

func (s *Server) deleteEnterprise(c *gin.Context) {
	service, ok := s.requireIdentityService(c)
	if !ok {
		return
	}
	if err := service.DeleteEnterprise(c.Request.Context(), c.Param("id")); err != nil {
		writeIdentityError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func enterpriseManager(c *gin.Context) (identity.Principal, bool) {
	principal, ok := CurrentPrincipal(c)
	if !ok || principal.Role != identity.RoleMember || principal.EnterpriseID == "" || principal.EnterpriseRole != identity.EnterpriseAdmin {
		abortAuthorization(c, http.StatusForbidden, "forbidden", "只有企业管理员可以访问企业管理功能")
		return principal, false
	}
	return principal, true
}

func (s *Server) listEnterpriseUsers(c *gin.Context) {
	principal, ok := enterpriseManager(c)
	if !ok {
		return
	}
	service, ok := s.requireIdentityService(c)
	if !ok {
		return
	}
	rows, err := service.EnterpriseUsers(c.Request.Context(), principal)
	if err != nil {
		writeIdentityError(c, err)
		return
	}
	views := make([]identity.UserView, 0, len(rows))
	for _, row := range rows {
		views = append(views, identity.ViewUser(row))
	}
	c.JSON(http.StatusOK, gin.H{"users": views})
}

func (s *Server) enterpriseBilling(c *gin.Context) {
	principal, ok := enterpriseManager(c)
	if !ok || !s.requireBilling(c) {
		return
	}
	rows, err := s.billing.EnterpriseInvoices(c.Request.Context(), c.Query("month"), c.Query("user_id"), principal.EnterpriseID, principal.UserID)
	if err != nil {
		respondBillingError(c, err)
		return
	}
	type callTime struct {
		StartedAt        *time.Time `json:"started_at,omitempty"`
		ConnectedSeconds int64      `json:"connected_seconds"`
		SourceNumber     string     `json:"source_number,omitempty"`
		Peer             string     `json:"peer,omitempty"`
	}
	type summary struct {
		Month            string     `json:"month"`
		UserID           string     `json:"user_id"`
		Username         string     `json:"username"`
		MonthlyCents     int64      `json:"monthly_cents"`
		UsageCents       int64      `json:"usage_cents"`
		TotalCents       int64      `json:"total_cents"`
		Calls            int        `json:"calls"`
		ConnectedSeconds int64      `json:"connected_seconds"`
		BilledSeconds    int64      `json:"billed_seconds"`
		CallTimes        []callTime `json:"call_times,omitempty"`
	}
	includeCallTimes := c.Query("include_call_times") == "1"
	result := make([]summary, 0, len(rows))
	for _, row := range rows {
		stat := summary{
			Month: row.Month, UserID: row.UserID, Username: row.Username, MonthlyCents: row.MonthlyCents,
			UsageCents: row.UsageCents, TotalCents: row.TotalCents, Calls: len(row.Calls),
			ConnectedSeconds: row.ConnectedSeconds,
		}
		for _, call := range row.Calls {
			stat.BilledSeconds += call.BilledSeconds
			if includeCallTimes {
				stat.CallTimes = append(stat.CallTimes, callTime{
					StartedAt: call.StartedAt, ConnectedSeconds: call.ConnectedSeconds,
					SourceNumber: call.SourceNumber, Peer: call.Peer,
				})
			}
		}
		result = append(result, stat)
	}
	c.JSON(http.StatusOK, gin.H{"invoices": result})
}
