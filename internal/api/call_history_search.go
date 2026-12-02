package api

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/db"
)

func callHistorySearch(c businessContext, limit int) (db.VoiceCallSearch, error) {
	search := db.VoiceCallSearch{
		Resource:   c.Query("resource_type"),
		ResourceID: strings.TrimSpace(c.Query("resource_id")),
		PoolID:     strings.TrimSpace(c.Query("pool_id")),
		Caller:     strings.TrimSpace(c.Query("caller")),
		Limit:      limit,
	}
	if search.Resource != "" || search.ResourceID != "" {
		if db.VoiceCallResourceColumn(search.Resource) == "" || search.ResourceID == "" {
			return search, errors.New("请选择有效的通话资源")
		}
	}
	var err error
	if offset := c.Query("offset"); offset != "" {
		search.Offset, err = strconv.Atoi(offset)
		if err != nil || search.Offset < 0 {
			return search, errors.New("offset 必须为非负整数")
		}
	}
	for _, bound := range []struct {
		key   string
		value *time.Time
	}{
		{"started_from", &search.StartedFrom},
		{"started_to", &search.StartedTo},
	} {
		if raw := c.Query(bound.key); raw != "" {
			*bound.value, err = time.Parse(time.RFC3339, raw)
			if err != nil {
				return search, errors.New("通话开始时间必须包含时区")
			}
		}
	}
	if !search.StartedFrom.IsZero() && !search.StartedTo.IsZero() && !search.StartedTo.After(search.StartedFrom) {
		return search, errors.New("截止时间必须晚于起始时间")
	}
	return search, nil
}

type callHistoryOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

func (s *Server) handleCallHistoryFilters(c *gin.Context) {
	principal, ok := CurrentPrincipal(c)
	if !ok {
		abortAuthorization(c, http.StatusUnauthorized, "unauthorized", "未授权")
		return
	}
	if db.DB == nil || s.resourceInitErr != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"code": "resource_unavailable", "message": "通话资源服务不可用"})
		return
	}
	rows, err := db.NewVoiceCallStore(db.DB).FilterValuesByUser(c.Request.Context(), principal.UserID)
	if err != nil {
		writeResourceError(c, err)
		return
	}
	devices, cards, profiles, numbers := map[string]string{}, map[string]string{}, map[string]string{}, map[string]string{}
	pools, callers := map[string]string{}, map[string]string{}
	for _, row := range rows {
		devices[row.DeviceID] = row.DeviceID
		cards[row.CardID] = shortHistoryID(row.CardID)
		profiles[row.ProfileID] = shortHistoryID(row.ProfileID)
		if row.ProfileName != "" {
			profiles[row.ProfileID] = row.ProfileName + " · " + profiles[row.ProfileID]
		}
		numbers[row.NumberID] = row.LocalNumber
		pools[row.PoolID] = row.PoolName
		callers[row.Caller] = row.Caller
	}
	c.JSON(http.StatusOK, gin.H{
		"resources": gin.H{
			"device": historyOptions(devices), "card": historyOptions(cards),
			"profile": historyOptions(profiles), "number": historyOptions(numbers),
		},
		"pools": historyOptions(pools), "callers": historyOptions(callers),
	})
}

func shortHistoryID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return "…" + id[len(id)-8:]
}

func historyOptions(values map[string]string) []callHistoryOption {
	result := make([]callHistoryOption, 0, len(values))
	for value, label := range values {
		if value == "" {
			continue
		}
		if label == "" {
			label = shortHistoryID(value)
		}
		result = append(result, callHistoryOption{Value: value, Label: label})
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Label == result[j].Label {
			return result[i].Value < result[j].Value
		}
		return result[i].Label < result[j].Label
	})
	return result
}
