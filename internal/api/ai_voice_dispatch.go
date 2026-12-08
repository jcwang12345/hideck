package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/yibaiba/hideck/internal/aivoice"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/outbound"
	"github.com/yibaiba/hideck/internal/phone"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
)

type aiVoiceLine struct {
	candidate dispatch.Candidate
	resource  resourcecatalog.CurrentVoiceResource
	country   string
}

func (s *Server) aiVoiceLines(ctx context.Context) ([]aiVoiceLine, error) {
	if s.phone == nil || s.dispatcher == nil || s.pool == nil || s.resourceCatalog == nil {
		return nil, nil
	}
	if err := s.reconcileLiveNumberLocations(ctx); err != nil {
		return nil, err
	}
	numbers, err := s.resourceCatalog.ListPhoneNumbers(ctx)
	if err != nil {
		return nil, err
	}
	cards, err := s.resourceCatalog.List(ctx)
	if err != nil {
		return nil, err
	}

	byProfile := make(map[string][]resourcecatalog.PhoneNumber, len(numbers))
	for _, number := range numbers {
		if number.SubscriptionProfileID != nil {
			id := *number.SubscriptionProfileID
			byProfile[id] = append(byProfile[id], number)
		}
	}
	// These candidates use direct leases from the inventory. There is no
	// persisted pool or membership requirement for an AI outreach call.
	inventory := resourcecatalog.NumberPoolView{
		NumberPool: resourcecatalog.NumberPool{ID: dispatch.DirectPoolPrefix + "ai-voice", Enabled: true},
	}
	for _, card := range cards {
		if strings.TrimSpace(card.LastDeviceID) == "" {
			continue
		}
		container := resourcecatalog.CardContainer{ID: card.ID, Type: card.Type, LastDeviceID: card.LastDeviceID}
		for _, profile := range card.Profiles {
			for _, number := range byProfile[profile.ID] {
				identity := resourcecatalog.SubscriptionProfile{ID: profile.ID, ICCID: profile.ICCID, IMSI: profile.IMSI}
				inventory.Members = append(inventory.Members, resourcecatalog.NumberPoolMemberView{
					NumberPoolMember: resourcecatalog.NumberPoolMember{Enabled: true, PhoneNumberID: number.ID},
					Number:           number, Profile: &identity, Card: &container,
				})
			}
		}
	}
	if len(inventory.Members) == 0 {
		return nil, nil
	}
	candidates, err := s.buildDispatchCandidates(ctx, true, inventory)
	if err != nil {
		return nil, err
	}
	members := make(map[string]resourcecatalog.NumberPoolMemberView, len(inventory.Members))
	for _, member := range inventory.Members {
		members[member.Number.ID] = member
	}
	var ready []aiVoiceLine
	for _, candidate := range s.dispatcher.EligibleCandidates(ctx, candidates) {
		if !candidate.AlreadyActive || !candidate.IMSReady {
			continue
		}
		member := members[candidate.NumberID]
		country := callerRegion(member.Number.E164)
		if country != "" {
			ready = append(ready, aiVoiceLine{
				candidate: candidate,
				resource:  resourcecatalog.CurrentVoiceResource{Number: member.Number, Profile: *member.Profile, Card: *member.Card},
				country:   country,
			})
		}
	}
	return ready, nil
}

func (w *aiVoiceWorker) dispatchReadyCalls(ctx context.Context, s *Server, now time.Time, activeDevices, numberCooldown *sync.Map, operations *sync.WaitGroup) error {
	batches, err := w.dueBatches(ctx, now)
	if err != nil || len(batches) == 0 {
		return err
	}
	lines, err := s.aiVoiceLines(ctx)
	if err != nil {
		return err
	}
	busy := func(line aiVoiceLine) bool {
		_, active := activeDevices.Load(line.candidate.DeviceID)
		if active {
			return true
		}
		if until, cooling := numberCooldown.Load(line.candidate.NumberID); cooling {
			if now.Before(until.(time.Time)) {
				return true
			}
			numberCooldown.Delete(line.candidate.NumberID)
		}
		return false
	}
	return w.dispatchAIVoiceBatches(ctx, s.resourceCatalog, batches, lines, now, busy, func(item aivoice.Recipient, batch aivoice.Batch, line aiVoiceLine) {
		activeDevices.Store(line.candidate.DeviceID, true)
		operations.Go(func() {
			defer activeDevices.Delete(line.candidate.DeviceID)
			err := w.dial(ctx, item, batch, func(ctx context.Context, samples []int16) (phone.PromptResult, error) {
				return s.placeAIVoiceCall(ctx, batch, item, line, samples)
			})
			var limited *outbound.LimitedError
			if errors.Is(err, errAIVoiceWait) && errors.As(err, &limited) && limited.Reason == "source_number_daily" {
				// Recheck the limit after a minute so raising it in settings takes effect promptly.
				numberCooldown.Store(line.candidate.NumberID, time.Now().Add(time.Minute))
			}
		})
	})
}

func (w *aiVoiceWorker) dispatchAIVoiceBatches(ctx context.Context, catalog *resourcecatalog.Service, batches []aivoice.Batch, lines []aiVoiceLine, now time.Time, busy func(aiVoiceLine) bool, start func(aivoice.Recipient, aivoice.Batch, aiVoiceLine)) error {
	for _, batch := range batches {
		if !batch.CanDial(now) {
			continue
		}
		var allowed map[string]bool
		var remaining int64
		if batch.PoolID != "" {
			// Existing approvals retain the pool and concurrency they authorized.
			if catalog == nil {
				continue
			}
			pool, err := catalog.GetNumberPool(ctx, batch.PoolID, batch.ApprovedBy, true)
			if errors.Is(err, resourcecatalog.ErrNotFound) || (err == nil && !pool.Enabled) {
				continue
			}
			if err != nil {
				return err
			}
			allowed = make(map[string]bool, len(pool.Members))
			for _, member := range pool.Members {
				allowed[member.Number.ID] = member.Enabled
			}
			var dialing int64
			if err := w.db.WithContext(ctx).Model(&aivoice.Recipient{}).
				Where("batch_id = ? AND status = ?", batch.ID, aivoice.Dialing).Count(&dialing).Error; err != nil {
				return err
			}
			remaining = int64(batch.Parallelism) - dialing
		}
		var items []aivoice.Recipient
		if err := w.db.WithContext(ctx).
			Where("batch_id = ? AND status = ? AND next_run <= ? AND COALESCE(attempts,0) = 0 AND COALESCE(call_id,'') = ''", batch.ID, aivoice.Queued, now.UTC()).
			Order("next_run, id").Find(&items).Error; err != nil {
			return err
		}
		for _, item := range items {
			if allowed != nil && remaining <= 0 {
				break
			}
			country := callerRegion(item.Phone)
			if country == "" {
				if err := w.db.WithContext(ctx).Model(&item).Where("status = ?", aivoice.Queued).
					Updates(map[string]any{"status": aivoice.Failed, "failure": "destination_country_unknown"}).Error; err != nil {
					return err
				}
				w.removeAudio([]string{item.ID})
				continue
			}
			line, found := matchAIVoiceLine(lines, item.Phone, country, allowed, busy)
			if !found {
				if item.Failure != "line_wait" {
					if err := w.db.WithContext(ctx).Model(&item).Where("status = ?", aivoice.Queued).
						Update("failure", "line_wait").Error; err != nil {
						return err
					}
				}
				continue
			}
			claimed, err := w.claimDial(ctx, now, item.ID)
			if err != nil {
				return err
			}
			if !claimed {
				continue
			}
			remaining--
			start(item, batch, line)
		}
	}
	return nil
}

func matchAIVoiceLine(lines []aiVoiceLine, callee, country string, allowed map[string]bool, busy func(aiVoiceLine) bool) (aiVoiceLine, bool) {
	for _, line := range lines {
		if line.country != country || (allowed != nil && !allowed[line.candidate.NumberID]) || busy(line) {
			continue
		}
		if _, err := checkOutboundDestination(line.resource.Number, callee, line.resource.Profile.IMSI); err == nil {
			return line, true
		}
	}
	return aiVoiceLine{}, false
}
