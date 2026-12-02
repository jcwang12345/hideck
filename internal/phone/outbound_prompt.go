package phone

import (
	"context"
	"errors"
	"time"
)

type outboundPrompt struct {
	ready chan struct{}
	call  *activeCall
}

type PromptResult struct {
	CallID   string
	Answered bool
	Played   bool
	Status   string
	Outcome  string
}

// PlayOutboundPrompt uses the usual SIP call and RTP media path without a browser.
func (s *Service) PlayOutboundPrompt(ctx context.Context, request StartCallRequest, pcm []int16, rate int, bind func(string) error) (result PromptResult, err error) {
	samples, err := resamplePCM(pcm, rate, browserClockRate)
	if err != nil || len(samples) == 0 || len(samples) > 60*browserClockRate {
		return result, errors.New("phone: invalid outbound prompt audio")
	}
	lease, err := randomToken(32)
	if err != nil {
		return result, err
	}
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	media, err := s.media.CreateHeadless(request.Owner)
	if err != nil {
		return result, err
	}
	defer s.media.Remove(media.ID)
	request.MediaID, request.Lease = media.ID, lease
	prompt := &outboundPrompt{ready: make(chan struct{})}
	view, err := s.startCall(ctx, request, prompt)
	if view.CallID == "" {
		return result, err
	}
	result.CallID = view.CallID
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if hangupErr := s.Hangup(cleanup, request.Owner, view.CallID, lease); hangupErr != nil {
			err = errors.Join(err, hangupErr)
		}
		s.mu.RLock()
		result.Answered = prompt.call.view.AnsweredAt != nil
		result.Status = prompt.call.view.Status
		if result.Outcome == "" {
			result.Outcome = prompt.call.record.OutcomeKind
		}
		s.mu.RUnlock()
	}()
	if bindErr := bind(view.CallID); bindErr != nil {
		return result, errors.Join(err, bindErr)
	}
	if err != nil {
		return result, err
	}

	answerTimeout := time.NewTimer(40 * time.Second)
	defer answerTimeout.Stop()
	select {
	case <-ctx.Done():
		return result, ctx.Err()
	case <-answerTimeout.C:
		result.Outcome = "no_answer"
		return result, nil
	case <-prompt.call.terminalDone:
		return result, nil
	case <-prompt.ready:
	}
	result.Played, err = media.playFinitePrompt(ctx, samples)
	return result, err
}

func (s *MediaSession) playFinitePrompt(ctx context.Context, samples []int16) (bool, error) {
	ticker := time.NewTicker(jitterTick)
	defer ticker.Stop()
	// The bridge primes the first RTP frame during media attachment.
	var sequence uint16 = 2
	timestamp := uint32(2 * browserSamplesPerFrame)
	for offset := 0; offset < len(samples); offset += browserSamplesPerFrame {
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-s.closed:
			return false, nil
		case <-ticker.C:
		}
		if sessionClosed(s.closed) {
			return false, nil
		}
		frame := make([]int16, browserSamplesPerFrame)
		copy(frame, samples[offset:min(offset+browserSamplesPerFrame, len(samples))])
		if err := s.writePromptRTP(sequence, timestamp, encodePCMU(frame)); err != nil {
			if sessionClosed(s.closed) {
				return false, nil
			}
			return false, err
		}
		sequence++
		timestamp += browserSamplesPerFrame
	}
	// Allow the final frame to drain before signaling BYE.
	drain := time.NewTimer(250 * time.Millisecond)
	defer drain.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-s.closed:
		return false, nil
	case <-drain.C:
		return !sessionClosed(s.closed), nil
	}
}
