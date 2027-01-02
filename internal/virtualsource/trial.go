//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"sync"
	"time"

	"streambridge/internal/media"
)

// At most one editor trial may use the shared two-worker budget. Both sides
// of a comparison own a reference to one clock and one source decoder. An
// updated draft can replace the effect side while the reference side plays.
var trials struct {
	sync.Mutex
	active *trial
}

type trial struct {
	parent           *Source
	child            *Source
	ctx              context.Context
	cancel           context.CancelFunc
	done             chan struct{}
	pair             [32]byte
	original, effect bool
}

// TrialInput makes an editor-only sibling, never a subscriber of the on-air
// channel. lifetime belongs to the input, and the caller must release its
// reference on request cancellation. A zero pair cannot be joined.
func (s *Source) TrialInput(lifetime context.Context, pair [32]byte, original bool) (*media.Fanout, context.Context, func(), error) {
	if lifetime.Err() != nil || s.config.Disabled || s.viewers != nil || original && pair == [32]byte{} {
		return nil, nil, nil, ErrProgramUnavailable
	}
	trials.Lock()
	defer trials.Unlock()
	t := trials.active
	if t == nil {
		select {
		case workers <- struct{}{}:
		default:
			return nil, nil, nil, ErrViewerCapacity
		}
		cfg, spec := s.config, s.spec
		// The trial starts at the beginning. Calendar and variable gates,
		// item filters and the protected upstream renditions still apply.
		spec.Clock, spec.StartAt = "shared", ""
		spec.PersistProgress = false
		cfg.VirtualSource = &spec
		out := media.NewLimitedFanout(media.Limits{
			QueueSize: cfg.QueueSize, QueueBytes: cfg.QueueMaxKiB * 1024,
			MaxAge: time.Duration(cfg.QueueMaxMS) * time.Millisecond, MaxSessions: 2,
		})
		child := New(cfg, s.generation, out, nil)
		child.private = true
		ctx, cancel := context.WithCancel(lifetime)
		t = &trial{parent: s, child: child, ctx: ctx, cancel: cancel, done: make(chan struct{}), pair: pair}
		trials.active = t
		go t.run()
	} else if t.parent != s || t.ctx.Err() != nil || pair == [32]byte{} || pair != t.pair {
		return nil, nil, nil, ErrViewerCapacity
	}
	using := &t.effect
	if original {
		using = &t.original
	}
	if *using {
		return nil, nil, nil, ErrViewerCapacity
	}
	*using = true
	return t.child.output, t.ctx, sync.OnceFunc(func() {
		trials.Lock()
		*using = false
		last := !t.original && !t.effect
		if last {
			t.cancel()
		}
		trials.Unlock()
		if last {
			<-t.done
		}
	}), nil
}

func (t *trial) run() {
	defer func() {
		t.cancel()
		trials.Lock()
		trials.active = nil
		<-workers
		close(t.done)
		trials.Unlock()
	}()
	// Publish the trial registration before capturing immutable bindings.
	// A concurrent rebind then either precedes this read or cancels the
	// child. Never take more than one live binding lock at a time.
	s := t.parent
	s.inputs.mu.Lock()
	t.child.inputs.feeds = s.inputs.feeds
	s.inputs.mu.Unlock()
	s.programFilters.mu.Lock()
	t.child.programFilters.specs = s.programFilters.specs
	s.programFilters.mu.Unlock()
	if c := s.conditions; c != nil {
		c.mu.Lock()
		t.child.conditions.current.Store(c.current.Load())
		closed := c.closed
		c.mu.Unlock()
		if closed {
			return
		}
	}
	t.child.supervise(t.ctx)
}

// parent updates never wait on a child or an encoder while holding a binding
// lock. Renewals of an existing lease share its new deadline atomically.
func (s *Source) updateTrial(renew *conditionSnapshot) {
	trials.Lock()
	defer trials.Unlock()
	if t := trials.active; t != nil && t.parent == s {
		if renew == nil {
			t.cancel()
		} else {
			t.child.conditions.current.Store(renew)
		}
	}
}

// Prefer an unused permit, then preempt the single speculative worker. Do
// not grant capacity until the child and its temporary files have gone.
func tryPlaybackPermit(ctx context.Context) bool {
	trials.Lock()
	select {
	case workers <- struct{}{}:
		trials.Unlock()
		return true
	default:
	}
	t := trials.active
	if t == nil {
		trials.Unlock()
		return false
	}
	t.cancel()
	trials.Unlock()
	select {
	case <-ctx.Done():
		return false
	case <-t.done:
	}
	select {
	case workers <- struct{}{}:
		return true
	default:
		return false
	}
}
