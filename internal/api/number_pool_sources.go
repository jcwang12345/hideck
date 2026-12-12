package api

import (
	"context"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/internal/terminal"
)

func learnedProfileNumber(index db.SIMPhoneNumberIndex, iccid, imsi string) string {
	imsi = strings.TrimSpace(imsi)
	var number string
	if iccid = db.CanonicalICCID(iccid); iccid != "" {
		number = index.ByICCID[iccid]
	} else {
		number = index.ByIMSI[imsi]
	}
	number = strings.TrimSpace(number)
	if !resourcecatalog.ValidE164(number) && number != "" {
		number = db.NormalizePhoneContactNumberWithRegion(number, device.PhoneNumberRegionForIMSI(imsi))
	}
	if !resourcecatalog.ValidE164(number) {
		return ""
	}
	return number
}

func (s *Server) currentDeviceNumber(ctx context.Context, index db.SIMPhoneNumberIndex, card resourcecatalog.CardContainerDTO, profile resourcecatalog.SubscriptionProfileDTO) string {
	if !profile.Present || !profile.Active || card.LastDeviceID == "" {
		return ""
	}
	if _, _, remote := terminal.ParseDeviceKey(card.LastDeviceID); remote {
		d, ok := s.routingDevice(ctx, card.LastDeviceID)
		if !ok || !d.Online || d.Switching || !sameICCID(d.ICCID, profile.ICCID) {
			return ""
		}
		if resourcecatalog.ValidE164(d.Number) {
			return d.Number
		}
		return learnedProfileNumber(index, profile.ICCID, profile.IMSI)
	}
	if s.pool != nil {
		worker := s.pool.GetWorker(card.LastDeviceID)
		if worker == nil || s.pool.IsESIMSwitching(card.LastDeviceID) {
			return ""
		}
		if iccid := db.CanonicalICCID(profile.ICCID); iccid != "" {
			if db.CanonicalICCID(worker.CurrentICCID()) != iccid {
				return ""
			}
		} else if profile.IMSI == "" || strings.TrimSpace(worker.GetCachedIMSI()) != strings.TrimSpace(profile.IMSI) {
			return ""
		}
	}
	return learnedProfileNumber(index, profile.ICCID, profile.IMSI)
}

type catalogNumberProfile struct {
	card    *resourcecatalog.CardContainerDTO
	profile resourcecatalog.SubscriptionProfileDTO
	number  string
}

func (s *Server) syncDetectedNumberInventory(ctx context.Context, service *resourcecatalog.Service, profiles map[string]catalogNumberProfile) error {
	detected := make(map[string]string)
	for id, source := range profiles {
		if source.profile.Present && source.profile.Active && source.number != "" &&
			s.catalogNumberDeviceStatus(ctx, source) == "current" {
			detected[id] = source.number
		}
	}
	return service.SyncDetectedPhoneNumbers(ctx, detected)
}

func (s *Server) catalogNumberProfiles(ctx context.Context, service *resourcecatalog.Service) (map[string]catalogNumberProfile, error) {
	index, err := db.GetLearnedSIMPhoneNumberIndex()
	if err != nil {
		return nil, err
	}
	cards, err := service.List(ctx)
	if err != nil {
		return nil, err
	}
	profiles := make(map[string]catalogNumberProfile)
	remoteDevices := s.terminalResources.all(ctx)
	for i := range cards {
		card := &cards[i]
		for _, profile := range card.Profiles {
			number := learnedProfileNumber(index, profile.ICCID, profile.IMSI)
			if d, ok := remoteDevices[card.LastDeviceID]; ok && d.Online && !d.Switching {
				d = s.projectCloudSIMVoice(d)
				if learned := d.ProfileNumbers[db.CanonicalICCID(profile.ICCID)]; resourcecatalog.ValidE164(learned) {
					number = learned
				}
				if sameICCID(d.ICCID, profile.ICCID) && resourcecatalog.ValidE164(d.Number) {
					number = d.Number
				}
			}
			profiles[profile.ID] = catalogNumberProfile{card: card, profile: profile, number: number}
		}
	}
	return profiles, nil
}

func verifiedCatalogNumber(profiles map[string]catalogNumberProfile, number resourcecatalog.PhoneNumber) (catalogNumberProfile, bool) {
	if number.SubscriptionProfileID == nil || number.E164 == "" {
		return catalogNumberProfile{}, false
	}
	source, found := profiles[*number.SubscriptionProfileID]
	return source, found && source.number == number.E164
}

func (s *Server) catalogNumberDeviceStatus(ctx context.Context, source catalogNumberProfile) string {
	if s.pool == nil || source.card.LastDeviceID == "" {
		return "unknown"
	}
	deviceID := source.card.LastDeviceID
	if _, _, remote := terminal.ParseDeviceKey(deviceID); remote {
		d, ok := s.terminalDeviceResource(ctx, deviceID)
		switch {
		case !ok || !d.Online:
			return "offline"
		case d.Switching:
			return "switching"
		case sameICCID(d.ICCID, source.profile.ICCID):
			return "current"
		case !source.profile.Present:
			return "not_present"
		}
		for _, card := range d.Cards {
			for _, profile := range card.Profiles {
				if sameICCID(profile.ICCID, source.profile.ICCID) {
					return "inactive_profile"
				}
			}
		}
		return "not_present"
	}
	worker := s.pool.GetWorker(deviceID)
	if worker == nil {
		return "offline"
	}
	if s.pool.IsESIMSwitching(deviceID) {
		return "switching"
	}
	profileICCID := db.CanonicalICCID(source.profile.ICCID)
	currentICCID := db.CanonicalICCID(worker.CurrentICCID())
	if profileICCID == "" {
		currentIMSI := strings.TrimSpace(worker.GetCachedIMSI())
		if currentIMSI == "" || strings.TrimSpace(source.profile.IMSI) == "" {
			return "unknown"
		}
		if currentIMSI == strings.TrimSpace(source.profile.IMSI) {
			return "current"
		}
		return "not_present"
	}
	if currentICCID == profileICCID {
		return "current"
	}
	if !source.profile.Present {
		return "not_present"
	}
	if currentICCID == "" {
		return "unknown"
	}
	if source.card.Type != resourcecatalog.CardContainerTypeEUICC {
		return "not_present"
	}
	if worker.EsimMgr != nil {
		for _, group := range worker.EsimMgr.CachedProfileGroups() {
			var hasCurrent, hasTarget bool
			for _, profile := range group.Profiles {
				iccid := db.CanonicalICCID(profile.ICCID)
				hasCurrent = hasCurrent || iccid == currentICCID
				hasTarget = hasTarget || iccid == profileICCID
			}
			if hasCurrent && hasTarget {
				return "inactive_profile"
			}
		}
	}
	return "not_current"
}

func (s *Server) importCurrentDeviceNumber(c *gin.Context, service *resourcecatalog.Service, actorID string, request upsertPhoneNumberRequest) (resourcecatalog.PhoneNumber, error) {
	if request.SubscriptionProfileID == "" {
		return resourcecatalog.PhoneNumber{}, errors.New("resource catalog: 请先选择设备号码")
	}
	if err := s.syncCachedCardResources(c, service); err != nil {
		return resourcecatalog.PhoneNumber{}, err
	}
	ctx := c.Request.Context()
	cards, err := service.List(ctx)
	if err != nil {
		return resourcecatalog.PhoneNumber{}, err
	}
	index, err := db.GetLearnedSIMPhoneNumberIndex()
	if err != nil {
		return resourcecatalog.PhoneNumber{}, err
	}
	label := ""
	if request.Label != nil {
		label = *request.Label
	}
	for _, card := range cards {
		for _, profile := range card.Profiles {
			if profile.ID != request.SubscriptionProfileID {
				continue
			}
			if number := s.currentDeviceNumber(ctx, index, card, profile); number != "" {
				if (request.E164 != "" && request.E164 != number) || (request.DisplayNumber != "" && request.DisplayNumber != number) {
					return resourcecatalog.PhoneNumber{}, errors.New("resource catalog: 号码与设备识别结果不一致，请刷新后重新选择")
				}
				return service.ImportDeviceNumber(ctx, actorID, resourcecatalog.PhoneNumberInput{
					SubscriptionProfileID: profile.ID, E164: number, Label: label, Status: request.Status, AllowedCallingCodes: request.AllowedCallingCodes, SharedIncoming: request.SharedIncoming,
				})
			}
		}
	}
	return resourcecatalog.PhoneNumber{}, errors.New("resource catalog: 所选设备当前未识别到有效号码，请刷新后重试")
}

func updateNumberMetadata(ctx context.Context, service *resourcecatalog.Service, actorID string, request upsertPhoneNumberRequest) (resourcecatalog.PhoneNumber, error) {
	number, err := service.GetPhoneNumber(ctx, request.ID)
	if err != nil {
		return number, err
	}
	profileID := ""
	if number.SubscriptionProfileID != nil {
		profileID = *number.SubscriptionProfileID
	}
	if (request.E164 != "" && request.E164 != number.E164) ||
		(request.SubscriptionProfileID != "" && request.SubscriptionProfileID != profileID) ||
		(request.DisplayNumber != "" && request.DisplayNumber != number.DisplayNumber) {
		return number, errors.New("resource catalog: 已保存的号码及 SIM 归属不能在此修改")
	}
	status := request.Status
	if status == "" {
		status = number.Status
	}
	label := number.Label
	if request.Label != nil {
		label = *request.Label
	}
	return service.UpsertPhoneNumber(ctx, actorID, resourcecatalog.PhoneNumberInput{
		ID: number.ID, E164: number.E164, SubscriptionProfileID: profileID,
		DisplayNumber: number.DisplayNumber, Label: label, Status: status, AllowedCallingCodes: request.AllowedCallingCodes, SharedIncoming: request.SharedIncoming,
	})
}

func (s *Server) validateNewPoolNumbers(ctx context.Context, service *resourcecatalog.Service, poolID, actorID string, members []resourcecatalog.PoolMemberInput) error {
	if len(members) == 0 {
		return nil
	}
	pool, err := service.GetNumberPool(ctx, poolID, actorID, true)
	if err != nil {
		return err
	}
	// Keep existing pool assignments editable and removable even if a legacy
	// number can no longer be verified. Dispatch checks every candidate again.
	existing := make(map[string]bool, len(pool.Members))
	for _, member := range pool.Members {
		existing[member.PhoneNumberID] = true
	}
	profiles, err := s.catalogNumberProfiles(ctx, service)
	if err != nil {
		return err
	}
	for _, member := range members {
		id := strings.TrimSpace(member.PhoneNumberID)
		if existing[id] {
			continue
		}
		number, err := service.GetPhoneNumber(ctx, id)
		if _, verified := verifiedCatalogNumber(profiles, number); err != nil || !verified {
			return errors.New("resource catalog: 请选择已核验的设备号码加入号码池")
		}
	}
	return nil
}
