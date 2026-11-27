package api

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/billing"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/pkg/logger"
	"gorm.io/gorm"
)

func (s *Server) registerBillingRoutes(api *gin.RouterGroup) {
	admin := api.Group("/billing", RequireRole(identity.RoleAdmin))
	admin.GET("/plans", s.listBillingPlans)
	admin.POST("/plans", s.saveBillingPlan)
	admin.PATCH("/plans/:id", s.saveBillingPlan)
	admin.GET("/subscriptions", s.listBillingSubscriptions)
	admin.GET("/users/:id", s.getUserBilling)
	admin.POST("/users/:id", s.assignUserBilling)
	admin.PATCH("/users/:id/subscriptions/:subscription", s.updateUserBilling)
	admin.DELETE("/users/:id/subscriptions/:subscription", s.deleteUserBilling)
	admin.POST("/users/:id/subscriptions/:subscription/end", s.endUserBilling)
	admin.GET("/invoices", s.listBillingInvoices)
}

func (s *Server) requireBilling(c *gin.Context) bool {
	if s.billing == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "billing_unavailable", "message": "套餐服务暂不可用"})
		return false
	}
	return true
}

func respondBillingError(c *gin.Context, err error) {
	status, code, message := http.StatusInternalServerError, "billing_error", "套餐操作失败"
	switch {
	case errors.Is(err, billing.ErrInvalid):
		status, code, message = http.StatusBadRequest, "invalid_billing", err.Error()
	case errors.Is(err, billing.ErrNotFound), errors.Is(err, identity.ErrUserNotFound):
		status, code, message = http.StatusNotFound, "billing_not_found", "套餐或用户不存在"
	case errors.Is(err, billing.ErrConflict):
		status, code, message = http.StatusConflict, "number_reserved", err.Error()
	case errors.Is(err, billing.ErrSubscriptionUsed):
		status, code, message = http.StatusConflict, "subscription_used", err.Error()
	case errors.Is(err, identity.ErrUserInCall):
		status, code, message = http.StatusConflict, "user_in_call", "该用户正在通话，请在挂断后再修改套餐"
	case errors.Is(err, billing.ErrSubscriptionInactive):
		status, code, message = http.StatusForbidden, "subscription_inactive", err.Error()
	case errors.Is(err, billing.ErrForbidden):
		status, code, message = http.StatusForbidden, "number_not_bound", err.Error()
	default:
		logger.Error("套餐请求失败", "err", err)
	}
	c.JSON(status, gin.H{"code": code, "message": message, "request_id": requestID(c)})
}

func (s *Server) listBillingPlans(c *gin.Context) {
	if !s.requireBilling(c) {
		return
	}
	plans, err := s.billing.Plans(c.Request.Context())
	if err != nil {
		respondBillingError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"plans": plans})
}

func (s *Server) saveBillingPlan(c *gin.Context) {
	if !s.requireBilling(c) {
		return
	}
	var input struct {
		Name    string          `json:"name"`
		Enabled bool            `json:"enabled"`
		Pricing billing.Pricing `json:"pricing"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		respondBillingError(c, billing.ErrInvalid)
		return
	}
	plan, err := s.billing.SavePlan(c.Request.Context(), c.Param("id"), input.Name, input.Pricing, input.Enabled)
	if err != nil {
		respondBillingError(c, err)
		return
	}
	s.auditBilling(c, "billing.plan_saved", "billing_plan", plan.ID, plan.Terms)
	c.JSON(http.StatusOK, gin.H{"plan": plan})
}

func (s *Server) listBillingSubscriptions(c *gin.Context) {
	if !s.requireBilling(c) {
		return
	}
	items, err := s.billing.SubscriptionStatements(c.Request.Context(), c.Query("month"))
	if err != nil {
		respondBillingError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscriptions": items})
}

func (s *Server) getUserBilling(c *gin.Context) {
	if !s.requireBilling(c) {
		return
	}
	items, err := s.billing.Subscriptions(c.Request.Context(), c.Param("id"))
	if err != nil {
		respondBillingError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"subscriptions": items})
}

func (s *Server) assignUserBilling(c *gin.Context) {
	if !s.requireBilling(c) {
		return
	}
	var input billing.Assignment
	if err := c.ShouldBindJSON(&input); err != nil {
		respondBillingError(c, billing.ErrInvalid)
		return
	}
	item, err := s.billing.Assign(c.Request.Context(), c.Param("id"), input)
	if err != nil {
		respondBillingError(c, err)
		return
	}
	s.auditBilling(c, "billing.subscription_assigned", "billing_subscription", item.ID, item)
	c.JSON(http.StatusCreated, gin.H{"subscription": item})
}

func (s *Server) updateUserBilling(c *gin.Context) {
	if !s.requireBilling(c) {
		return
	}
	var input billing.Assignment
	if err := c.ShouldBindJSON(&input); err != nil {
		respondBillingError(c, billing.ErrInvalid)
		return
	}
	item, err := s.billing.UpdateSubscription(c.Request.Context(), c.Param("id"), c.Param("subscription"), input)
	if err != nil {
		respondBillingError(c, err)
		return
	}
	s.auditBilling(c, "billing.subscription_updated", "billing_subscription", item.ID, item)
	c.JSON(http.StatusOK, gin.H{"subscription": item})
}

func (s *Server) deleteUserBilling(c *gin.Context) {
	if !s.requireBilling(c) {
		return
	}
	item, err := s.billing.DeleteSubscription(c.Request.Context(), c.Param("id"), c.Param("subscription"))
	if err != nil {
		respondBillingError(c, err)
		return
	}
	s.auditBilling(c, "billing.subscription_deleted", "billing_subscription", item.ID, item)
	c.Status(http.StatusNoContent)
}

func (s *Server) endUserBilling(c *gin.Context) {
	if !s.requireBilling(c) {
		return
	}
	var input struct {
		EndsOn string `json:"ends_on"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		respondBillingError(c, billing.ErrInvalid)
		return
	}
	id := c.Param("subscription")
	if err := s.billing.End(c.Request.Context(), c.Param("id"), id, input.EndsOn); err != nil {
		respondBillingError(c, err)
		return
	}
	s.auditBilling(c, "billing.subscription_ended", "billing_subscription", id, input)
	c.Status(http.StatusNoContent)
}

func (s *Server) auditBilling(c *gin.Context, action, kind, id string, value any) {
	if s.resourceCatalog == nil {
		return
	}
	principal, _ := CurrentPrincipal(c)
	if err := s.resourceCatalog.RecordAudit(c.Request.Context(), principal.UserID, action, kind, id, value); err != nil {
		logger.Warn("记录套餐审计失败", "action", action, "err", err)
	}
}

func (s *Server) listBillingInvoices(c *gin.Context) {
	if !s.requireBilling(c) {
		return
	}
	items, err := s.billing.Invoices(c.Request.Context(), c.Query("month"), c.Query("user_id"))
	if err != nil {
		respondBillingError(c, err)
		return
	}
	if c.Query("format") != "csv" {
		c.JSON(http.StatusOK, gin.H{"invoices": items})
		return
	}
	var content bytes.Buffer
	content.WriteString("\uFEFF")
	writer := csv.NewWriter(&content)
	money := func(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }
	// Spreadsheet programs may evaluate a leading equals sign, plus, minus or at sign.
	safe := func(value string) string {
		if normalized := strings.TrimSpace(value); normalized != "" && strings.ContainsRune("=+-@", rune(normalized[0])) {
			return "'" + value
		}
		return value
	}
	_ = writer.Write([]string{"账期", "用户", "类型", "套餐", "主叫号码", "被叫号码", "期间或通话标识", "计费秒数", "应收金额（元）"})
	for _, item := range items {
		for _, fee := range item.Fees {
			_ = writer.Write([]string{item.Month, safe(item.Username), "月费", safe(fee.PlanName), "", "",
				fee.StartsOn + " ～ " + fee.EndsOn + "（结束日不计）", "", money(fee.FeeCents)})
		}
		for _, call := range item.Calls {
			_ = writer.Write([]string{item.Month, safe(item.Username), "通话费", safe(call.PlanName), safe(call.SourceNumber),
				safe(call.Peer), safe(call.CallID), strconv.FormatInt(call.BilledSeconds, 10), money(call.ChargeCents)})
		}
	}
	writer.Flush()
	c.Header("Content-Disposition", `attachment; filename="sky-card-billing.csv"`)
	c.Data(http.StatusOK, "text/csv; charset=utf-8", content.Bytes())
}

func (s *Server) memberPoolViews(ctx context.Context, userID string) (billing.Access, []resourcecatalog.NumberPoolView, error) {
	var access billing.Access
	var err error
	if s.billing != nil {
		access, err = s.billing.Access(ctx, userID)
		if err != nil {
			return access, nil, err
		}
	}
	var pools []resourcecatalog.NumberPoolView
	if access.Managed {
		if access.Subscription == nil {
			return access, nil, nil
		}
		byPool := make(map[string]map[string]bool)
		for _, line := range access.Subscription.Lines {
			if byPool[line.PoolID] == nil {
				byPool[line.PoolID] = make(map[string]bool)
			}
			byPool[line.PoolID][line.NumberID] = true
		}
		for id, bound := range byPool {
			view, err := s.resourceCatalog.GetNumberPool(ctx, id, userID, true)
			if errors.Is(err, resourcecatalog.ErrNotFound) {
				continue
			}
			if err != nil {
				return access, nil, err
			}
			if !view.Enabled {
				continue
			}
			members := view.Members[:0]
			for _, member := range view.Members {
				if bound[member.Number.ID] {
					members = append(members, member)
				}
			}
			view.Members, view.Users, view.Policies = members, nil, nil
			pools = append(pools, view)
		}
	} else {
		// Existing grants still scope incoming calls and SMS until a package
		// takes effect. Outbound calls require an active subscription.
		pools, err = s.resourceCatalog.ListNumberPools(ctx, userID, false)
		if err != nil {
			return access, nil, err
		}
	}
	if s.billing == nil {
		return access, pools, nil
	}
	ids := make([]string, 0)
	for _, pool := range pools {
		for _, member := range pool.Members {
			ids = append(ids, member.Number.ID)
		}
	}
	owners, err := s.billing.ExclusiveOwners(ctx, ids)
	if err != nil {
		return access, nil, err
	}
	for i := range pools {
		members := pools[i].Members[:0]
		for _, member := range pools[i].Members {
			if owner := owners[member.Number.ID]; owner == "" || owner == userID {
				members = append(members, member)
			}
		}
		pools[i].Members = members
	}
	return access, pools, nil
}

func (s *Server) chargeDetails(ctx context.Context, records []phone.CallRecord) (map[string]billing.CallCharge, error) {
	if s.billing == nil {
		return nil, nil
	}
	ids := make([]string, 0, len(records))
	for _, record := range records {
		if record.RequestID != "" {
			ids = append(ids, record.RequestID)
		}
		if record.EndedAt != nil {
			if err := s.billing.Finalize(ctx, record); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, err
			}
		}
	}
	return s.billing.Charges(ctx, ids)
}
