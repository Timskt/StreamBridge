package gb28181

import (
	"context"
	"time"
)

func (t *targetState) scheduleActiveAt(at time.Time) (bool, error) {
	if t.disabled.Load() {
		return false, nil
	}
	if t.cfg.Schedule == nil {
		return true, nil
	}
	if t.scheduleErr != nil {
		return false, t.scheduleErr
	}
	return t.scheduleMatcher.ActiveAt(at), nil
}

// ensureScheduleLoopLocked is called under lifecycle so its WaitGroup Add
// cannot race with Run beginning shutdown and waiting for workers.
func (m *Manager) ensureScheduleLoopLocked() {
	m.mu.Lock()
	var scheduled bool
	for _, target := range m.targets {
		if target.cfg.Schedule != nil && !target.disabled.Load() {
			scheduled = true
			break
		}
	}
	ctx := m.ctx
	m.mu.Unlock()
	if !scheduled {
		if m.scheduleCancel != nil {
			m.scheduleCancel()
			m.scheduleCancel = nil
		}
		return
	}
	if ctx == nil || m.scheduleCancel != nil {
		return
	}
	interval := m.scheduleInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ctx, m.scheduleCancel = context.WithCancel(ctx)
	m.workers.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.reconcileSchedules(ctx, now)
			}
		}
	})
}

func (m *Manager) reconcileSchedules(ctx context.Context, at time.Time) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if m.ready && ctx.Err() == nil {
		m.applySchedules(m.targets, at)
	}
}

// The lifecycle lock excludes reload and shutdown. Cancel all expired
// windows before waiting on any registrar, so the last target never gets
// an additional network timeout for every other closing window.
func (m *Manager) applySchedules(targets []*targetState, at time.Time) {
	m.routes.Lock()
	closing := m.transitionTargets(targets, at)
	m.routes.Unlock()
	m.waitStoppedTargets(closing)
}

// transitionTargets runs under routes and lifecycle. Callers wait for the
// workers only after releasing routes, so other targets can receive SIP.
func (m *Manager) transitionTargets(targets []*targetState, at time.Time) []*targetState {
	var closing []*targetState
	for _, target := range targets {
		wanted, err := target.scheduleActiveAt(at)
		if err != nil {
			m.log("GB target schedule evaluation failed", "target", target.cfg.ID, "error", err)
			wanted = false
		}
		if target.active.Load() == wanted {
			continue
		}
		if wanted {
			m.startTarget(target)
			target.active.Store(true)
		} else {
			m.stopTarget(target)
			closing = append(closing, target)
		}
	}
	return closing
}

func (m *Manager) stopTarget(target *targetState) {
	target.active.Store(false)
	if target.disabled.Load() {
		for _, session := range m.dialogs.sessionsForTarget(target) {
			session.requestClose("target_disabled")
		}
	}
	if target.cancel != nil {
		target.cancel()
	}
}

func (m *Manager) waitStoppedTargets(closing []*targetState) {
	if len(closing) != 0 && m.dialogs != nil {
		m.dialogs.stopRetired()
	}
	waitTargetWorkers(closing)
}

func waitTargetWorkers(closing []*targetState) {
	for _, target := range closing {
		if target.workerStarted {
			<-target.done
			target.workerStarted = false
			target.done = nil
			target.cancel = nil
		}
	}
}
