package api

import (
	"context"
	"errors"

	"github.com/yibaiba/hideck/internal/device"
	"github.com/yibaiba/hideck/internal/dispatch"
	"github.com/yibaiba/hideck/internal/resourcecatalog"
)

func checkOutboundDestination(number resourcecatalog.PhoneNumber, callee, imsi string) (string, error) {
	destination, err := number.OutboundDestination(callee, device.PhoneNumberRegionForIMSI(imsi))
	switch {
	case errors.Is(err, resourcecatalog.ErrDestinationNotAllowed):
		return "", dispatchAttemptError{code: "destination_not_allowed", err: err}
	case err != nil:
		return "", dispatchAttemptError{code: "invalid_destination", err: err}
	default:
		return destination, nil
	}
}

// Recheck after preparing the line, since switching a profile or registering
// IMS may take long enough for the administrator to change the whitelist.
func (s *Server) currentOutboundDestination(ctx context.Context, numberID, callee, imsi string) (string, error) {
	number, err := s.resourceCatalog.GetPhoneNumber(ctx, numberID)
	if err != nil {
		return "", dispatchAttemptError{code: "dispatch_unavailable", err: err}
	}
	return checkOutboundDestination(number, callee, imsi)
}

func filterDestinationCandidates(candidates []dispatch.Candidate, pools map[string]resourcecatalog.NumberPoolView, callee string) ([]dispatch.Candidate, error) {
	eligible := candidates[:0]
	var blocked error
	for _, candidate := range candidates {
		member, found := dispatchMember(pools[candidate.PoolID], candidate.NumberID)
		if !found || member.Profile == nil {
			continue
		}
		if _, err := checkOutboundDestination(member.Number, callee, member.Profile.IMSI); err != nil {
			if blocked == nil || errors.Is(err, resourcecatalog.ErrDestinationNotAllowed) {
				blocked = err
			}
			continue
		}
		eligible = append(eligible, candidate)
	}
	if len(eligible) > 0 {
		return eligible, nil
	}
	return eligible, blocked
}

func (s *Server) managedOutboundDestination(ctx context.Context, managed *managedOutboundLease) (string, error) {
	return s.currentOutboundDestination(ctx, managed.Reservation.Lease.NumberID, managed.Reservation.Request.Callee, managed.Resource.Profile.IMSI)
}
