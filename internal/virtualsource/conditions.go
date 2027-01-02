//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"math/bits"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/config"
)

// A shared channel keeps only the result and expiry of each expression. The
// variable store owns all values. Inserts, the director and the media worker
// read one consistent snapshot without taking the gateway lock.
type programConditions struct {
	plans     map[int]*config.AppearancePlan // zero-based configuration indexes
	current   atomic.Pointer[conditionSnapshot]
	mu        sync.Mutex // serializes revocation with a paced AU + PS commit
	timer     *time.Timer
	closed    bool
	using     uint32 // active item bit, zero for automatic backup
	published uint32 // items possibly held in queues or replay history
	cancel    context.CancelCauseFunc
	previews  map[int]conditionalPreview
}

type conditionalPreview struct {
	ctx    context.Context
	cancel context.CancelFunc
}

type conditionSnapshot struct {
	allowed uint32
	until   [32]time.Time
	changed chan struct{}
}

func newProgramConditions(items []config.VirtualItem) *programConditions {
	if len(items) > len(conditionSnapshot{}.until) {
		return nil // Source.Run rejects an oversized playlist before playback.
	}
	var c *programConditions
	for index, item := range items {
		if item.Disabled || item.Condition == nil {
			continue
		}
		if c == nil {
			c = &programConditions{plans: make(map[int]*config.AppearancePlan)}
			c.current.Store(&conditionSnapshot{changed: make(chan struct{})})
		}
		// Source.Run separately rejects an invalid configuration. Until then
		// even a malformed condition must remain unavailable to preview.
		c.plans[index], _ = item.Condition.Compile()
	}
	return c
}

// SetProgramVariables evaluates only the plans affected by a store write.
// Neither callback is retained. A nil matches refreshes the whole channel.
func (s *Source) SetProgramVariables(matches func(string) bool, lookup func(string) ([]byte, time.Time)) {
	c := s.conditions
	if c == nil || s.config.Disabled {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	now := time.Now()
	previous := c.current.Load()
	var next *conditionSnapshot
	for index, plan := range c.plans {
		if plan == nil || matches != nil && !slices.ContainsFunc(plan.VariableKeys(), matches) {
			continue
		}
		until := plan.MatchUntil(now, lookup)
		if until.Equal(previous.until[index]) {
			continue
		}
		if next == nil {
			next = new(*previous)
		}
		next.until[index] = until
	}
	if next != nil {
		s.applyConditions(next, now)
	}
}

func (s *Source) expireConditions() {
	c := s.conditions
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		s.applyConditions(new(*c.current.Load()), time.Now())
	}
}

// One timer for all currently matching items. Renewing a still-valid TTL
// changes the deadline without disturbing the decoder or an open preview.
func (s *Source) applyConditions(next *conditionSnapshot, now time.Time) {
	c := s.conditions
	var first time.Time
	previous := c.current.Load()
	next.allowed = 0
	var revoked uint32
	for index := range c.plans {
		// A write may arrive after a lease expired but before its timer ran.
		// Even if the replacement is true, the previous lease ended.
		if previous.allowed&(1<<index) != 0 && !now.Before(previous.until[index]) {
			revoked |= 1 << index
		}
		until := next.until[index]
		if !now.Before(until) {
			next.until[index] = time.Time{}
			continue
		}
		next.allowed |= 1 << index
		if first.IsZero() || until.Before(first) {
			first = until
		}
	}
	revoked |= previous.allowed &^ next.allowed
	changed := previous.allowed != next.allowed || revoked != 0
	if changed {
		next.changed = make(chan struct{})
	}
	c.current.Store(next)
	if changed {
		s.updateTrial(nil)
		if c.cancel != nil && (c.using == 0 || c.using&revoked != 0) {
			c.cancel(errProgramWindowChanged)
		}
		for index, preview := range c.previews {
			if revoked&(1<<index) != 0 {
				preview.cancel()
				delete(c.previews, index)
			}
		}
		if c.published&revoked != 0 {
			s.output.Flush()
			s.history.Clear()
			c.published = 0
		}
		close(previous.changed)
	} else {
		s.updateTrial(next)
	}
	switch {
	case first.IsZero():
		if c.timer != nil {
			c.timer.Stop()
		}
	case c.timer == nil:
		c.timer = time.AfterFunc(time.Until(first), s.expireConditions)
	default:
		c.timer.Reset(time.Until(first))
	}
}

func (c *programConditions) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.timer != nil {
		c.timer.Stop()
	}
	for index, preview := range c.previews {
		preview.cancel()
		delete(c.previews, index)
	}
}

func (c *programConditions) permits(item programItem, now time.Time) bool {
	return item.item.Condition == nil || c != nil && now.Before(c.current.Load().until[item.index])
}

// A live cue has no encoder of its own. Cancel its shared authorization
// context on revocation even if the on-air channel has no audience.
func (s *Source) ProgramPreviewContext(ctx context.Context, itemIndex int) (context.Context, bool) {
	if itemIndex < 1 || itemIndex > len(s.spec.Playlist) {
		return nil, false
	}
	index := itemIndex - 1
	if s.spec.Playlist[index].Disabled || s.config.Disabled {
		return nil, false
	}
	if s.spec.Playlist[index].Condition == nil {
		return ctx, true
	}
	c := s.conditions
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || !time.Now().Before(c.current.Load().until[index]) {
		return nil, false
	}
	if preview, ok := c.previews[index]; ok {
		return preview.ctx, true
	}
	if c.previews == nil {
		c.previews = make(map[int]conditionalPreview)
	}
	child, cancel := context.WithCancel(ctx)
	c.previews[index] = conditionalPreview{ctx: child, cancel: cancel}
	return child, true
}

// Only the single channel worker may bind. Observe the same wake channel
// used to decide that a backup is needed, avoiding lost wakeups on startup.
func (c *programConditions) bind(parent context.Context, part encodingPart) (context.Context, func(), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	snap := c.current.Load()
	if c.closed {
		return nil, nil, errProgramWindowChanged
	}
	var bit uint32
	if part.waiting != nil {
		if part.waiting != snap.changed {
			return nil, nil, errProgramWindowChanged
		}
	} else {
		index := part.itemIndex - 1
		if index < 0 || index >= len(snap.until) || !time.Now().Before(snap.until[index]) {
			return nil, nil, errProgramWindowChanged
		}
		bit = 1 << index
	}
	ctx, cancel := context.WithCancelCause(parent)
	c.using, c.cancel = bit, cancel
	return ctx, func() {
		c.mu.Lock()
		c.using, c.cancel = 0, nil
		c.mu.Unlock()
		cancel(nil)
	}, nil
}

// The TTL timer may run late under load. Recheck the actual clock at commit,
// after pacing, including synthesized audio for which there is no part.
func (c *programConditions) admit(ctx context.Context) error {
	c.mu.Lock()
	if err := context.Cause(ctx); err != nil {
		c.mu.Unlock()
		return err
	}
	if c.using != 0 {
		if !time.Now().Before(c.current.Load().until[bits.TrailingZeros32(c.using)]) {
			c.mu.Unlock()
			return errProgramWindowChanged
		}
		c.published |= c.using
	}
	return nil
}
