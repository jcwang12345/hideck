package phone

import (
	"context"
	"strings"
	"time"
)

const statusJoinable = "joinable"

func joinInvitation(view CallView) CallView {
	return CallView{
		CallID: view.CallID, DeviceID: view.DeviceID, Direction: view.Direction,
		Peer: view.Peer, Status: statusJoinable, StartedAt: view.StartedAt,
		AnsweredAt: view.AnsweredAt, ReadOnly: true,
	}
}

func (call *activeCall) awaitingSharedOwner() bool {
	return call.sharedIncoming && !call.terminal && call.owner == "" && call.controlPending &&
		call.view.Status == StatusConnected
}

func (call *activeCall) guestView(lease string) CallView {
	view := call.view
	view.UserID, view.MediaID = call.sharedGuest.Owner, call.sharedGuest.ID
	view.ReadOnly = !secureEqual(call.sharedGuest.Lease, lease)
	view.SharedGuest, view.SharedJoined = true, true
	return view
}

// canJoinLocked requires s.mu. The primary media continues to own the one SIM leg.
func (s *Service) canJoinLocked(call *activeCall) bool {
	if call == nil || call.terminal || !call.sharedIncoming || call.autoAnswered ||
		call.sharedGuest != nil || call.view.Status != StatusConnected || call.view.Held ||
		call.owner == "" || s.deviceWaiting[call.view.DeviceID] != "" {
		return false
	}
	media := s.media.Get(call.mediaID)
	return media != nil && media.track != nil && !media.receiveOnly && !sessionClosed(media.closed)
}

func (s *Service) JoinScoped(ctx context.Context, scope AccessScope, request ControlRequest) (CallView, error) {
	if err := scope.validate(); err != nil {
		return CallView{}, err
	}
	callID, owner := strings.TrimSpace(request.CallID), strings.TrimSpace(scope.UserID)
	s.mu.RLock()
	call := s.calls[callID]
	allowed := s.canJoinLocked(call) && call.owner != owner
	var target incomingTarget
	if allowed {
		target = call.incomingTarget
	}
	s.mu.RUnlock()
	if !allowed || !scope.allowsIncoming(target) ||
		s.sharedIncoming == nil || !s.sharedIncoming(ctx, target.iccid, target.callee) {
		return CallView{}, ErrAccessDenied
	}
	call.mediaRefresh.Lock()
	defer call.mediaRefresh.Unlock()
	guest, reservation, err := s.reserveControlledMedia(owner, request.MediaID, request.Lease)
	if err != nil {
		return CallView{}, err
	}
	defer s.releaseMediaReservation(reservation)
	s.mu.Lock()
	if s.calls[callID] != call || !s.canJoinLocked(call) || call.owner == owner || guest.receiveOnly ||
		sessionClosed(guest.closed) || s.userHasLiveCallLocked(owner) {
		s.mu.Unlock()
		return CallView{}, ErrAccessDenied
	}
	primary := s.media.Get(call.mediaID)
	pendingDrop, err := s.bindMediaLocked(callID, reservation)
	if err != nil {
		s.mu.Unlock()
		return CallView{}, err
	}
	primary.attachSharedAudio(guest)
	call.sharedGuest = guest
	call.view.SharedJoined = true
	view := call.guestView(guest.Lease)
	s.mu.Unlock()
	s.resumePendingMediaDrop(guest.ID, pendingDrop)
	s.publish("call_guest_joined", call)
	return view, nil
}

func (s *Service) userHasLiveCallLocked(owner string) bool {
	for _, call := range s.calls {
		if !call.terminal && (call.owner == owner || (call.sharedGuest != nil && call.sharedGuest.Owner == owner)) {
			return true
		}
	}
	return false
}

func (s *Service) unbindSharedMediaLocked(call *activeCall) {
	guest := call.sharedGuest
	delete(s.mediaCalls, guest.ID)
	s.clearPendingMediaDropLocked(guest.ID)
	if primary := s.media.Get(call.mediaID); primary != nil {
		primary.detachSharedAudio(guest)
	}
}

func (s *Service) leaveSharedCall(owner, callID, lease string) (bool, error) {
	s.mu.Lock()
	call := s.calls[strings.TrimSpace(callID)]
	if call == nil || call.terminal || call.sharedGuest == nil || call.sharedGuest.Owner != strings.TrimSpace(owner) {
		s.mu.Unlock()
		return false, nil
	}
	guest := call.sharedGuest
	if !secureEqual(guest.Lease, lease) {
		s.mu.Unlock()
		return true, ErrAccessDenied
	}
	event := s.removeSharedGuestLocked(call)
	s.mu.Unlock()
	s.completeSharedDeparture(call, guest, event)
	return true, nil
}

func (s *Service) removeSharedGuestLocked(call *activeCall) Event {
	view := call.guestView("")
	s.unbindSharedMediaLocked(call)
	call.sharedGuest = nil
	call.view.SharedJoined = false
	now := time.Now()
	view.Status, view.EndedAt = StatusCompleted, &now
	return Event{Type: "call_ended", Call: view, Time: now, recipient: view.UserID}
}

func (s *Service) completeSharedDeparture(call *activeCall, guest *MediaSession, event Event) {
	s.events.publish(event)
	s.media.Remove(guest.ID)
	s.publish("call_guest_left", call)
}

func (s *Service) expireSharedGuest(call *activeCall, mediaID string, pending *pendingMediaDrop) {
	s.mu.Lock()
	guest := call.sharedGuest
	if call.terminal || guest == nil || guest.ID != mediaID || s.pendingMediaDrops[mediaID] != pending {
		s.mu.Unlock()
		return
	}
	event := s.removeSharedGuestLocked(call)
	s.mu.Unlock()
	s.completeSharedDeparture(call, guest, event)
}

func (s *Service) refreshSharedGuest(request RefreshRequest) (CallView, string, bool, error) {
	s.mu.RLock()
	call := s.calls[request.CallID]
	isGuest := call != nil && !call.terminal && call.sharedGuest != nil && call.sharedGuest.Owner == request.Owner
	s.mu.RUnlock()
	if !isGuest {
		return CallView{}, "", false, nil
	}
	call.mediaRefresh.Lock()
	defer call.mediaRefresh.Unlock()
	media, reservation, err := s.reserveOwnedMedia(request.Owner, request.MediaID)
	if err != nil {
		return CallView{}, "", true, err
	}
	defer s.releaseMediaReservation(reservation)
	s.mu.Lock()
	guest := call.sharedGuest
	primary := s.media.Get(call.mediaID)
	if s.calls[request.CallID] != call || call.terminal || guest == nil ||
		!guest.Matches(request.Owner, request.Lease) || primary == nil || media.receiveOnly || sessionClosed(media.closed) {
		s.mu.Unlock()
		return CallView{}, "", true, ErrAccessDenied
	}
	pendingDrop, err := s.bindMediaLocked(request.CallID, reservation)
	if err != nil {
		s.mu.Unlock()
		return CallView{}, "", true, err
	}
	s.unbindSharedMediaLocked(call)
	primary.attachSharedAudio(media)
	call.sharedGuest = media
	view := call.guestView(media.Lease)
	s.mu.Unlock()
	s.resumePendingMediaDrop(media.ID, pendingDrop)
	s.media.Remove(guest.ID)
	s.publish("media_recovered", call)
	return view, media.Lease, true, nil
}
