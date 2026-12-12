package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/yibaiba/hideck/internal/terminal"
	"golang.org/x/sync/singleflight"
)

const terminalDeviceListMaxAge = 30 * time.Second

type terminalDeviceListSnapshot struct {
	generation uint64
	readAt     time.Time
	reply      terminal.Reply
}

type terminalDeviceLists struct {
	mu       sync.Mutex
	byID     map[string]terminalDeviceListSnapshot
	inflight singleflight.Group
}

type terminalDeviceListResult struct {
	reply terminal.Reply
	stale bool
}

func (c *terminalResourceCache) readDeviceList(ctx context.Context, id string, generation uint64, request terminal.Request) (terminal.Reply, bool, error) {
	if generation == 0 {
		return terminal.Reply{}, false, terminal.ErrOffline
	}
	if request.Query != "" {
		reply, err := c.hub.CallGeneration(ctx, id, generation, request)
		return reply, false, err
	}
	key := id + "/" + strconv.FormatUint(generation, 10)
	result := c.deviceLists.inflight.DoChan(key, func() (any, error) {
		call, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		return c.refreshDeviceList(call, id, generation, request)
	})
	select {
	case <-ctx.Done():
		return terminal.Reply{}, false, ctx.Err()
	case result := <-result:
		if !c.hub.HasGeneration(id, generation) {
			return terminal.Reply{}, false, terminal.ErrOffline
		}
		if result.Err != nil {
			return terminal.Reply{}, false, result.Err
		}
		list := result.Val.(terminalDeviceListResult)
		return list.reply, list.stale, nil
	}
}

func (c *terminalResourceCache) refreshDeviceList(ctx context.Context, id string, generation uint64, request terminal.Request) (terminalDeviceListResult, error) {
	var reply terminal.Reply
	var err error
	for _, delay := range []time.Duration{0, 100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond} {
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				err = ctx.Err()
			}
		}
		if ctx.Err() != nil {
			break
		}
		reply, err = c.hub.CallGeneration(ctx, id, generation, request)
		if !errors.Is(err, terminal.ErrBusy) && (err != nil || reply.Status != http.StatusServiceUnavailable) {
			break
		}
	}
	lists := &c.deviceLists
	lists.mu.Lock()
	defer lists.mu.Unlock()
	if err == nil && reply.Status == http.StatusOK {
		if _, parseErr := mapTerminalDeviceIDs(reply.Body, id, false, nil); parseErr == nil {
			if lists.byID == nil {
				lists.byID = make(map[string]terminalDeviceListSnapshot)
			}
			lists.byID[id] = terminalDeviceListSnapshot{generation: generation, readAt: time.Now(), reply: reply}
		}
	}
	if errors.Is(err, terminal.ErrBusy) || errors.Is(err, context.DeadlineExceeded) ||
		(err == nil && reply.Status == http.StatusServiceUnavailable) {
		last := lists.byID[id]
		if last.generation == generation && time.Since(last.readAt) <= terminalDeviceListMaxAge {
			return terminalDeviceListResult{reply: last.reply, stale: true}, nil
		}
	}
	return terminalDeviceListResult{reply: reply}, err
}
