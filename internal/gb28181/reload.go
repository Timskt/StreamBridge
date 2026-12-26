package gb28181

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

// Binding is prepared by the application before changing any live routes.
// An unchanged input keeps its fanout and controller across target edits.
type Binding struct {
	ID       string
	Fanout   *media.Fanout
	Outputs  map[string]*media.Fanout
	Control  control.PTZ
	Snapshot func() status.Source
	Targets  []config.Platform
	Channels map[string]Channel
}

// Channel describes a virtual view available under the same registration.
type Channel struct {
	ID     string
	Name   string
	Fanout *media.Fanout
}

func (b Binding) targetChannels(target config.Platform) []Channel {
	var channels []Channel
	for _, id := range target.VirtualChannels {
		channels = append(channels, b.Channels[id])
	}
	return channels
}

func (b Binding) Output(name string) *media.Fanout {
	if name == "" {
		return b.Fanout
	}
	return b.Outputs[name]
}

// AddBinding is used before Run, when routes have no registered workers yet.
func (m *Manager) AddBinding(b Binding) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sourceMessages == nil {
		m.sourceMessages = make(map[string]*messageQueue)
	}
	if m.controls == nil {
		m.controls = make(map[string]control.PTZ)
	}
	if len(b.Targets) > 0 || b.Control != nil {
		m.sourceMessages[b.ID] = newMessageQueue(b.Fanout)
	}
	if b.Control != nil {
		m.controls[b.ID] = b.Control
	}
	if m.sourceReaders == nil {
		m.sourceReaders = make(map[string]func() status.Source)
	}
	m.sourceReaders[b.ID] = b.Snapshot
	for _, target := range b.Targets {
		t := m.newTarget(b.ID, target, b.Output(target.Filter))
		t.channels = b.targetChannels(target)
		m.targets = append(m.targets, t)
	}
}

func (m *Manager) prepareTarget(t *targetState) {
	t.ctx, t.cancel = context.WithCancel(m.ctx)
	t.done = make(chan struct{})
}

func (m *Manager) startTarget(t *targetState) {
	if t.workerStarted {
		return
	}
	if t.ctx == nil || t.ctx.Err() != nil {
		m.prepareTarget(t)
	}
	t.workerStarted = true
	m.workers.Go(func() {
		defer close(t.done)
		m.registerLoop(t.ctx, t)
	})
}

func newMessageQueue(fanout *media.Fanout) *messageQueue {
	return &messageQueue{fanout: fanout, messages: make(chan messageJob, 16), done: make(chan struct{})}
}

func (m *Manager) startQueue(q *messageQueue) {
	ctx, cancel := context.WithCancel(m.ctx)
	q.cancel = cancel
	m.workers.Go(func() {
		defer close(q.done)
		m.messageWorker(ctx, q.messages)
	})
}

func samePlatform(a, b config.Platform) bool {
	if !slices.Equal(a.MediaIPs, b.MediaIPs) {
		return false
	}
	a.MediaIPs, b.MediaIPs = nil, nil
	// Filter selects the media branch for this destination. It does not
	// change the registrar identity or SIP registration and dialog settings.
	a.Filter, b.Filter = "", ""
	a.VirtualChannels, b.VirtualChannels = nil, nil
	return reflect.DeepEqual(a, b)
}

// ReplaceBindings serializes activation with shutdown. Retire routes under
// the request barrier, then release it before any unregister network I/O.
func (m *Manager) ReplaceBindings(bindings []Binding) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if !m.ready {
		return errors.New("SIP manager is not accepting changes")
	}
	for _, b := range bindings {
		for _, target := range b.Targets {
			if b.Output(target.Filter) == nil {
				return errors.New("unknown GB video filter")
			}
			for _, channel := range b.targetChannels(target) {
				if channel.ID == "" || channel.Fanout == nil {
					return errors.New("unknown GB virtual channel")
				}
			}
			if target.Schedule != nil {
				if err := target.Schedule.Validate(); err != nil {
					return err
				}
			}
		}
	}
	type key struct {
		source, server, device string
	}
	old := make(map[key]*targetState, len(m.targets))
	for _, t := range m.targets {
		old[key{t.sourceID, t.cfg.Server, t.cfg.DeviceID}] = t
	}
	type reroute struct {
		target   *targetState
		filter   string
		output   *media.Fanout
		channels []Channel
	}
	var reroutes []reroute
	var next, kept, added []*targetState
	controls := make(map[string]control.PTZ)
	readers := make(map[string]func() status.Source, len(bindings))
	queues := make(map[string]*messageQueue, len(bindings))
	keptQueues := make(map[string]*messageQueue, len(m.sourceMessages))
	for _, binding := range bindings {
		readers[binding.ID] = binding.Snapshot
		if binding.Control != nil {
			controls[binding.ID] = binding.Control
		}
		if len(binding.Targets) == 0 && binding.Control == nil {
			continue
		}
		q := m.sourceMessages[binding.ID]
		if q == nil || q.fanout != binding.Fanout {
			q = newMessageQueue(binding.Fanout)
		} else {
			keptQueues[binding.ID] = q
		}
		queues[binding.ID] = q
		for _, cfg := range binding.Targets {
			output := binding.Output(cfg.Filter)
			channels := binding.targetChannels(cfg)
			k := key{binding.ID, cfg.Server, cfg.DeviceID}
			t := old[k]
			if t != nil && samePlatform(t.cfg, cfg) {
				if t.fanout != output || !slices.Equal(t.channels, channels) {
					reroutes = append(reroutes, reroute{target: t, filter: cfg.Filter, output: output, channels: channels})
				}
				kept = append(kept, t)
				delete(old, k)
			} else {
				t = m.newTarget(binding.ID, cfg, output)
				t.channels = channels
				added = append(added, t)
			}
			next = append(next, t)
		}
	}
	// No INVITE that chose an old target can finish after this point.
	m.routes.Lock()
	// Keep the SIP target and dialogs stable while replacing only their media
	// input. Sessions begin the new branch at its next random-access frame.
	for _, route := range reroutes {
		for _, session := range m.dialogs.sessionsForTarget(route.target) {
			previous, next := route.target.fanout, route.output
			if session.channelID != "" {
				previous, next = channelFanout(route.target.channels, session.channelID), channelFanout(route.channels, session.channelID)
			}
			if next == nil {
				session.closeWithReason("reload_channel_removed")
				continue
			}
			if previous == next {
				continue
			}
			subscriber, ok := next.Reserve(session.ctx)
			if !ok {
				route.target.mediaErrors.Add(1)
				session.closeWithReason("reload_media_capacity")
				m.log("retained dialog could not switch media branch", "target", route.target.cfg.ID)
				continue
			}
			if !session.replaceInput(subscriber) {
				subscriber.Stop()
			}
		}
		filter := route.filter
		route.target.filter.Store(&filter)
		route.target.fanout = route.output
	}
	m.mu.Lock()
	for _, route := range reroutes {
		route.target.channels = route.channels
	}
	m.targets = kept
	previousQueues, previousControls := m.sourceMessages, m.controls
	for id, q := range previousQueues {
		if queues[id] != q {
			q.cancel()
		}
	}
	m.sourceMessages = keptQueues
	m.controls = controls
	m.sourceReaders = readers
	m.mu.Unlock()
	m.routes.Unlock()
	for _, t := range old {
		if t.cancel != nil {
			t.cancel()
		}
	}
	m.dialogs.stopRetired()
	// A request may already be executing on the old camera. Let it unwind
	// and finish any watchdog stop before routing commands to its replacement.
	for id, q := range previousQueues {
		if queues[id] == q {
			continue
		}
		<-q.done
		if controller := previousControls[id]; controller != nil {
			if err := controller.Close(); err != nil && m.logger != nil {
				m.logger.Error("close retired camera controller", "source", id, "error", err)
			}
		}
	}
	// Wait for unregister before reusing a binding, even on a different source.
	for _, t := range old {
		if t.workerStarted && t.done != nil {
			<-t.done
			t.workerStarted = false
		}
	}
	m.applySchedules(kept, time.Now())
	// Publish the new routes only once every active target has a context.
	m.routes.Lock()
	m.mu.Lock()
	m.targets = next
	m.sourceMessages = queues
	m.mu.Unlock()
	for id, q := range queues {
		if keptQueues[id] != q {
			m.startQueue(q)
		}
	}
	for _, t := range added {
		if t.active.Load() {
			m.startTarget(t)
		}
	}
	m.routes.Unlock()
	m.ensureScheduleLoopLocked()
	m.log("GB28181 routes reloaded", "retained", len(kept), "retired", len(old), "started", len(added))
	return nil
}
