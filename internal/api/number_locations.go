package api

import (
	"context"
	"time"

	"github.com/yibaiba/hideck/internal/db"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
	"github.com/yibaiba/hideck/pkg/logger"
)

// RunNumberLocationSync keeps the catalog current even when nobody has the
// number pools page open. It only reads cached modem and eSIM observations.
func (s *Server) RunNumberLocationSync() {
	logger.Info("号码所在设备自动同步已启动")
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.shutdownCh:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
			err := s.reconcileLiveNumberLocations(ctx)
			cancel()
			if err != nil {
				logger.Warn("同步号码所在设备失败", "err", err)
			}
		}
	}
}

func (s *Server) reconcileLiveNumberLocations(ctx context.Context) error {
	if s.pool == nil || s.resourceCatalog == nil {
		return nil
	}
	observedAt := time.Now().UTC()
	remote, complete := s.terminalResources.snapshot(ctx)
	if !complete {
		return ctx.Err()
	}
	locations := make([]resourcecatalog.ObservedNumberLocation, 0, len(remote))
	for id, device := range remote {
		device = s.projectCloudSIMVoice(device)
		if device.Online && device.ICCID != "" {
			number, card := "", resourcecatalog.CardObservation{}
			if !device.Switching {
				number, card = device.Number, activeNumberCard(device.ICCID, device.Cards)
				if !card.CardPresent {
					number = ""
				}
			}
			locations = append(locations, resourcecatalog.ObservedNumberLocation{DeviceID: id, ICCID: device.ICCID, Number: number, Card: card})
		}
	}
	if !s.terminalCenterOnly {
		workers := s.pool.GetAllWorkers()
		if len(workers) > 0 {
			learned, err := db.GetLearnedSIMPhoneNumberIndex()
			if err != nil {
				return err
			}
			for _, worker := range workers {
				if worker == nil || !worker.GetCachedHealthy() {
					continue
				}
				iccid := worker.CurrentICCID()
				if iccid == "" {
					continue
				}
				location := resourcecatalog.ObservedNumberLocation{DeviceID: worker.ID, ICCID: iccid}
				if !s.pool.IsESIMSwitching(worker.ID) {
					location.Card = activeNumberCard(iccid, cachedCardObservations(worker, observedAt))
					if location.Card.CardPresent {
						location.Number = learnedProfileNumber(learned, iccid, worker.GetCachedIMSI())
					}
				}
				locations = append(locations, location)
			}
		}
	}
	return s.resourceCatalog.ReconcileNumberLocations(ctx, observedAt, locations)
}

func activeNumberCard(iccid string, cards []resourcecatalog.CardObservation) resourcecatalog.CardObservation {
	var matched resourcecatalog.CardObservation
	for _, card := range cards {
		if !card.CardPresent {
			continue
		}
		for _, profile := range card.Profiles {
			if profile.Active && sameICCID(iccid, profile.ICCID) {
				if matched.CardPresent {
					return resourcecatalog.CardObservation{}
				}
				matched = card
			}
		}
	}
	return matched
}
