package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/esim"
	"github.com/yibaiba/hideck/internal/identity"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/internal/terminal"
)

const maxScheduledSwitchTargets = 100

type switchProfileOption struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Active bool   `json:"active"`
	iccid  string
	aid    string
	eid    string
}

func (s *Server) registerScheduledProfileSwitchRoutes(api *gin.RouterGroup) {
	admin := api.Group("/scheduled-profile-switches", RequireRole(identity.RoleAdmin))
	admin.GET("", s.listScheduledProfileSwitches)
	admin.GET("/profiles", s.listScheduledSwitchProfiles)
	admin.POST("", s.createScheduledProfileSwitches)
	admin.POST("/:batch_id/cancel", s.cancelScheduledProfileSwitches)
}

func (s *Server) requireProfileSwitchScheduler(c *gin.Context) *profileSwitchScheduler {
	if s.scheduledProfileSwitches == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "定时切卡服务暂不可用"})
	}
	return s.scheduledProfileSwitches
}

func (s *Server) listScheduledProfileSwitches(c *gin.Context) {
	scheduler := s.requireProfileSwitchScheduler(c)
	if scheduler == nil {
		return
	}
	// Limit by batches to keep all devices in each displayed plan together.
	latest := scheduler.database.Model(&db.ScheduledProfileSwitch{}).Select("batch_id").
		Group("batch_id").Order("max(created_at) DESC, batch_id DESC").Limit(100)
	rows := make([]db.ScheduledProfileSwitch, 0)
	if err := scheduler.database.WithContext(c.Request.Context()).Where("batch_id IN (?)", latest).
		Order("created_at DESC, batch_id DESC, device_name, device_id").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "读取定时切卡计划失败"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": rows})
}

func (s *Server) listScheduledSwitchProfiles(c *gin.Context) {
	if s.requireProfileSwitchScheduler(c) == nil {
		return
	}
	deviceID := strings.TrimSpace(c.Query("device_id"))
	_, options, err := s.scheduledSwitchProfiles(c.Request.Context(), deviceID)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"profiles": options})
}

func (s *Server) scheduledSwitchProfiles(ctx context.Context, deviceID string) (string, []switchProfileOption, error) {
	if deviceID == "" || s.pool == nil {
		return "", nil, errors.New("请选择设备")
	}
	route, exists := s.routingDevice(ctx, deviceID)
	if !exists || !route.Online {
		return "", nil, errors.New("设备当前离线")
	}
	if !s.NetworkTerminalDevice(deviceID) {
		worker := s.pool.GetWorker(deviceID)
		if worker == nil {
			return "", nil, errors.New("设备当前离线")
		}
		route.Name = worker.Config.Name
		route.Cards = cachedCardObservations(worker, time.Now().UTC())
	}
	name := strings.TrimSpace(route.Name)
	if name == "" {
		name = deviceID
	}
	if node, _, ok := terminal.ParseDeviceKey(deviceID); ok {
		name = node + " / " + name
	}
	hasCachedProfiles := false
	for _, card := range route.Cards {
		if card.EID != "" && card.ISDRAID != "" && len(card.Profiles) > 0 {
			hasCachedProfiles = true
			break
		}
	}
	if !hasCachedProfiles && !route.Busy && !route.Switching && !s.scheduledSwitchHasPlatformCall(deviceID) {
		profiles, err := s.readScheduledSwitchCardProfiles(ctx, deviceID)
		if err != nil {
			return name, nil, err
		}
		for _, group := range profiles {
			card := resourcecatalog.CardObservation{CardPresent: true, EID: group.EID, ISDRAID: group.AIDHex}
			for _, row := range group.Profiles {
				card.Profiles = append(card.Profiles, resourcecatalog.ProfileObservation{
					ICCID: row.ICCID, Name: row.Name, ServiceProviderName: row.ServiceProviderName,
				})
			}
			route.Cards = append(route.Cards, card)
		}
	}
	options := make([]switchProfileOption, 0)
	for _, card := range route.Cards {
		eid := strings.ToLower(strings.TrimSpace(card.EID))
		aid := strings.ToLower(strings.TrimSpace(card.ISDRAID))
		if !card.CardPresent || eid == "" || aid == "" {
			continue
		}
		for _, profile := range card.Profiles {
			iccid := db.CanonicalICCID(profile.ICCID)
			if len(iccid) < 8 {
				continue
			}
			phone := route.ProfileNumbers[iccid]
			if phone == "" {
				phone, _ = db.GetPhoneNumberForSMSIdentity(db.SMSIdentity{ICCID: iccid})
			}
			label := strings.TrimSpace(profile.Name)
			if label == "" {
				label = strings.TrimSpace(profile.ServiceProviderName)
			}
			if phone != "" {
				if label == "" {
					label = phone
				} else {
					label = phone + " · " + label
				}
			}
			if label == "" {
				label = "档案"
			}
			label += " · ICCID 尾号 " + iccid[len(iccid)-4:]
			options = append(options, switchProfileOption{
				Key: eid + ":" + aid + ":" + iccid, Label: label, Active: sameICCID(route.ICCID, iccid),
				iccid: iccid, aid: aid, eid: eid,
			})
		}
	}
	sort.Slice(options, func(i, j int) bool { return options[i].Label < options[j].Label })
	return name, options, nil
}

func (s *Server) readScheduledSwitchCardProfiles(ctx context.Context, deviceID string) ([]esim.EUICCProfiles, error) {
	if node, local, remote := terminal.ParseDeviceKey(deviceID); remote {
		if s.networkTerminals == nil {
			return nil, errors.New("设备当前离线")
		}
		reply, err := s.networkTerminals.Call(ctx, node, terminal.Request{
			Operation: "GET /devices/:device_id/esim/profiles", DeviceID: local,
		})
		var profiles []esim.EUICCProfiles
		if err != nil || reply.Status != http.StatusOK || json.Unmarshal(reply.Body, &profiles) != nil {
			return nil, errors.New("读取 eSIM 档案失败，请确认设备空闲后重试")
		}
		return profiles, nil
	}
	if worker := s.pool.GetWorker(deviceID); worker != nil && worker.EsimMgr != nil {
		return worker.EsimMgr.GetProfiles()
	}
	return nil, nil
}

func (s *Server) createScheduledProfileSwitches(c *gin.Context) {
	scheduler := s.requireProfileSwitchScheduler(c)
	if scheduler == nil {
		return
	}
	var input struct {
		ScheduledAt time.Time `json:"scheduled_at"`
		Targets     []struct {
			DeviceID   string `json:"device_id"`
			ProfileKey string `json:"profile_key"`
		} `json:"targets"`
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	if err := c.ShouldBindJSON(&input); err != nil || len(input.Targets) == 0 || len(input.Targets) > maxScheduledSwitchTargets {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择要切换的设备及目标档案"})
		return
	}
	now := time.Now().UTC()
	if !input.ScheduledAt.After(now) {
		c.JSON(http.StatusBadRequest, gin.H{"message": "请选择未来的切换日期和时间"})
		return
	}
	actor, _ := CurrentPrincipal(c)
	batchID := uuid.NewString()
	seen := make(map[string]bool)
	rows := make([]db.ScheduledProfileSwitch, 0, len(input.Targets))
	for _, target := range input.Targets {
		id := strings.TrimSpace(target.DeviceID)
		if id == "" || seen[id] {
			c.JSON(http.StatusBadRequest, gin.H{"message": "每台设备只能选择一个目标档案"})
			return
		}
		seen[id] = true
		name, profiles, err := s.scheduledSwitchProfiles(c.Request.Context(), id)
		if err != nil {
			c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
			return
		}
		var selected switchProfileOption
		for _, profile := range profiles {
			if profile.Key == target.ProfileKey {
				selected = profile
				break
			}
		}
		if selected.Key == "" {
			c.JSON(http.StatusConflict, gin.H{"message": "目标档案已变更，请刷新后重新选择"})
			return
		}
		rows = append(rows, db.ScheduledProfileSwitch{
			ID: uuid.NewString(), BatchID: batchID, DeviceID: id, DeviceName: name, CreatedBy: actor.UserID,
			EID: selected.eid, AID: selected.aid, ICCID: selected.iccid, ProfileLabel: selected.Label,
			Status: profileSwitchPending, ScheduledAt: input.ScheduledAt.UTC(), NextAttemptAt: input.ScheduledAt.UTC(), CreatedAt: now,
		})
	}
	if err := scheduler.database.WithContext(c.Request.Context()).Create(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "保存定时切卡计划失败"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"items": rows})
}

func (s *Server) cancelScheduledProfileSwitches(c *gin.Context) {
	scheduler := s.requireProfileSwitchScheduler(c)
	if scheduler == nil {
		return
	}
	batchID := c.Param("batch_id")
	result := scheduler.database.WithContext(c.Request.Context()).Model(&db.ScheduledProfileSwitch{}).
		Where("batch_id = ? AND status IN ?", batchID, []string{profileSwitchPending, profileSwitchWaiting}).
		Updates(map[string]any{"status": profileSwitchCanceled, "finished_at": time.Now().UTC(), "message": "已取消"})
	if result.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "取消计划失败"})
		return
	}
	if result.RowsAffected == 0 {
		c.JSON(http.StatusConflict, gin.H{"message": "该计划没有可取消的设备"})
		return
	}
	c.Status(http.StatusNoContent)
}
