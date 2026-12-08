package phone

import (
	"strings"
	"sync"
)

func isPendingIncoming(view CallView) bool {
	return view.Direction == "inbound" && (view.Status == StatusRinging || view.Status == StatusWaiting)
}

func isUnclaimedIncoming(view CallView) bool {
	return view.UserID == "" && isPendingIncoming(view)
}

func (scope AccessScope) allowsIncoming(target incomingTarget) bool {
	return target.iccid != "" && scope.AllowIncoming != nil && scope.AllowIncoming(target.iccid, target.callee)
}

func (s *Service) authorizeIncoming(scope AccessScope, callID string) error {
	if err := scope.validate(); err != nil {
		return err
	}
	s.mu.RLock()
	call := s.calls[strings.TrimSpace(callID)]
	if call == nil || call.terminal || !isPendingIncoming(call.view) {
		s.mu.RUnlock()
		return ErrAccessDenied
	}
	view, target := call.view, call.incomingTarget
	s.mu.RUnlock()
	if scope.Administrator || view.UserID == strings.TrimSpace(scope.UserID) ||
		(isUnclaimedIncoming(view) && scope.allowsIncoming(target)) {
		return nil
	}
	return ErrAccessDenied
}

func (scope AccessScope) filterIncomingEvents(userID string, backlog []Event, stream <-chan Event, cancel func()) ([]Event, <-chan Event, func()) {
	// Catalog queries run on each subscriber's worker, outside the event hub's lock.
	visible := make(map[string]struct{})
	filter := func(event Event) (Event, bool) {
		view := event.Call
		if event.guest != nil && event.guest.UserID == userID {
			delete(visible, view.CallID)
			event.Call = *event.guest
			return event, true
		}
		if view.UserID == userID {
			delete(visible, view.CallID)
			return event, true
		}
		if isUnclaimedIncoming(view) && scope.allowsIncoming(event.incoming) {
			visible[view.CallID] = struct{}{}
			return event, true
		}
		if event.joinable && scope.allowsIncoming(event.incoming) {
			visible[view.CallID] = struct{}{}
			event.Type, event.Call = "call_joinable", joinInvitation(view)
			return event, true
		}
		_, seen := visible[view.CallID]
		if event.awaitingSharedOwner {
			return Event{}, false
		}
		changed := event.Type == "call_answered" || event.Type == "call_claimed" || event.Type == "call_ended"
		if seen || (changed && scope.allowsIncoming(event.incoming)) {
			delete(visible, view.CallID)
			event.Type = "call_removed"
			event.Call = CallView{CallID: view.CallID}
			return event, true
		}
		return Event{}, false
	}
	history := make([]Event, 0, len(backlog))
	for _, event := range backlog {
		if event, ok := filter(event); ok {
			history = append(history, event)
		}
	}
	safe := make(chan Event, subscriberBufferSize)
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() { close(done); cancel() })
	}
	go func() {
		defer close(safe)
		defer stop()
		for {
			select {
			case <-done:
				return
			case event, open := <-stream:
				if !open {
					return
				}
				if event, ok := filter(event); ok {
					select {
					case safe <- event:
					case <-done:
						return
					}
				}
			}
		}
	}()
	return history, safe, stop
}
