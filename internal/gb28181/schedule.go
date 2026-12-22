package gb28181

import "time"

func (t *targetState) scheduleActiveAt(at time.Time) (bool, error) {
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
	if m.scheduleStarted {
		return
	}
	m.mu.Lock()
	var scheduled bool
	for _, target := range m.targets {
		if target.cfg.Schedule != nil {
			scheduled = true
			break
		}
	}
	ctx := m.ctx
	m.mu.Unlock()
	if !scheduled || ctx == nil {
		return
	}
	interval := m.scheduleInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	m.scheduleStarted = true
	m.workers.Go(func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				m.reconcileSchedules(now)
			}
		}
	})
}

func (m *Manager) reconcileSchedules(at time.Time) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if m.ready {
		m.applySchedules(m.targets, at)
	}
}

// The lifecycle lock excludes reload and shutdown. Cancel all expired
// windows before waiting on any registrar, so the last target never gets
// an additional network timeout for every other closing window.
func (m *Manager) applySchedules(targets []*targetState, at time.Time) {
	var opening, closing []*targetState
	for _, target := range targets {
		if target.cfg.Schedule == nil {
			continue
		}
		wanted, err := target.scheduleActiveAt(at)
		if err != nil {
			m.log("GB target schedule evaluation failed", "target", target.cfg.ID, "error", err)
			wanted = false
		}
		if target.active.Load() == wanted {
			continue
		}
		if wanted {
			opening = append(opening, target)
		} else {
			closing = append(closing, target)
		}
	}
	if len(opening)+len(closing) == 0 {
		return
	}
	m.routes.Lock()
	for _, target := range closing {
		target.active.Store(false)
		if target.cancel != nil {
			target.cancel()
		}
	}
	for _, target := range opening {
		m.prepareTarget(target)
		target.active.Store(true)
		m.startTarget(target)
	}
	m.routes.Unlock()
	if len(closing) != 0 && m.dialogs != nil {
		m.dialogs.stopRetired()
	}
	for _, target := range closing {
		if target.workerStarted {
			<-target.done
			target.workerStarted = false
			target.done = nil
			target.cancel = nil
		}
	}
}
