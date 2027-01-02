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
	ID       string
	Name     string
	LocalID  string
	Fanout   *media.Fanout
	Disabled bool
}

func (b Binding) targetChannels(target config.Platform) []Channel {
	var channels []Channel
	for _, id := range target.VirtualChannels {
		channel := b.Channels[id]
		if !channel.Disabled {
			channels = append(channels, channel)
		}
	}
	return channels
}

func (b Binding) activeChannelIDs(target config.Platform) []string {
	var active []string
	for _, id := range target.VirtualChannels {
		if !b.Channels[id].Disabled {
			active = append(active, id)
		}
	}
	return active
}

func (b Binding) Output(name string) *media.Fanout {
	if name == "" {
		return b.Fanout
	}
	return b.Outputs[name]
}

func (b Binding) needsMessageQueue() bool {
	return slices.ContainsFunc(b.Targets, func(t config.Platform) bool { return !t.Disabled })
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
	if b.needsMessageQueue() {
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
		channels := b.targetChannels(target)
		target.VirtualChannels = b.activeChannelIDs(target)
		t := m.newTarget(b.ID, target, b.Output(target.Filter))
		t.channels = channels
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
	// Catalog names, routing and activation can change while preserving the target's SIP
	// identity, registration sequence and counters.
	a.Name, b.Name = "", ""
	a.Filter, b.Filter = "", ""
	a.VirtualChannels, b.VirtualChannels = nil, nil
	a.Disabled, b.Disabled = false, false
	a.PlaybackPaused, b.PlaybackPaused = false, false
	return reflect.DeepEqual(a, b)
}

// ReplaceBindings serializes activation with shutdown. Retire routes under
// the request barrier, then release it before any unregister network I/O.
func (m *Manager) ReplaceBindings(bindings []Binding) error {
	return m.ReplaceBindingsBeforeCommit(bindings, nil)
}

// ReplaceBindingsBeforeCommit calls beforeCommit after successful validation
// with the lifecycle lock held, before changing any route. The callback must
// not call lifecycle methods on this manager.
func (m *Manager) ReplaceBindingsBeforeCommit(bindings []Binding, beforeCommit func() error) error {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if !m.ready {
		return errors.New("SIP manager is not accepting changes")
	}
	for _, b := range bindings {
		for _, target := range b.Targets {
			if !target.Disabled && b.Output(target.Filter) == nil {
				return errors.New("unknown GB video filter")
			}
			for _, channel := range b.targetChannels(target) {
				if channel.ID == "" || !target.Disabled && channel.Fanout == nil {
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
		status   *targetRouteStatus
		output   *media.Fanout
		channels []Channel
	}
	type activation struct {
		target   *targetState
		disabled bool
	}
	type playbackDefault struct {
		target *targetState
		paused bool
	}
	var reroutes []reroute
	var activations []activation
	var playbackDefaults []playbackDefault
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
		if binding.needsMessageQueue() {
			q := m.sourceMessages[binding.ID]
			if q == nil || q.fanout != binding.Fanout || m.controls[binding.ID] != binding.Control {
				q = newMessageQueue(binding.Fanout)
			} else {
				keptQueues[binding.ID] = q
			}
			queues[binding.ID] = q
		}
		for _, cfg := range binding.Targets {
			output := binding.Output(cfg.Filter)
			channels := binding.targetChannels(cfg)
			cfg.VirtualChannels = binding.activeChannelIDs(cfg)
			k := key{binding.ID, cfg.Server, cfg.DeviceID}
			t := old[k]
			if t != nil && samePlatform(t.cfg, cfg) {
				previous := t.routeStatus.Load()
				statusChanged := previous.name != cfg.Name || previous.filter != cfg.Filter || !slices.Equal(previous.virtualChannels, cfg.VirtualChannels)
				if statusChanged || t.fanout != output || !slices.Equal(t.channels, channels) {
					route := &targetRouteStatus{name: cfg.Name, filter: cfg.Filter, virtualChannels: slices.Clone(cfg.VirtualChannels)}
					reroutes = append(reroutes, reroute{target: t, status: route, output: output, channels: channels})
				}
				if t.disabled.Load() != cfg.Disabled {
					activations = append(activations, activation{target: t, disabled: cfg.Disabled})
				}
				if t.playbackPolicy.Load().PlaybackPausedDefault != cfg.PlaybackPaused {
					playbackDefaults = append(playbackDefaults, playbackDefault{t, cfg.PlaybackPaused})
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
	if beforeCommit != nil {
		if err := beforeCommit(); err != nil {
			return err
		}
	}
	// No INVITE that chose an old target can finish after this point.
	var closing []*outputSession
	var disabled []*targetState
	m.routes.Lock()
	for _, change := range activations {
		change.target.disabled.Store(change.disabled)
		if change.disabled && change.target.active.Load() {
			m.stopTarget(change.target)
			disabled = append(disabled, change.target)
		}
	}
	for _, change := range playbackDefaults {
		closing = m.updatePlaybackPolicy(change.target, change.paused, "", closing)
	}
	// Keep the SIP target and dialogs stable while replacing only their media
	// input. Sessions begin the new branch at its next random-access frame.
	for _, route := range reroutes {
		if !route.target.disabled.Load() {
			closing = m.switchRouteSessions(route.target, route.output, route.status.filter, route.channels, closing)
		}
		route.target.fanout = route.output
	}
	m.mu.Lock()
	for _, route := range reroutes {
		route.target.channels = route.channels
		route.target.routeStatus.Store(route.status)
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
	for _, session := range closing {
		session.close()
	}
	for _, t := range old {
		if t.cancel != nil {
			t.cancel()
		}
	}
	m.dialogs.stopRetired()
	waitTargetWorkers(disabled)
	// A request may already be executing on the old camera. Let it unwind
	// and finish any watchdog stop before routing commands to its replacement.
	for id, q := range previousQueues {
		if queues[id] == q {
			continue
		}
		<-q.done
	}
	for id, controller := range previousControls {
		if controller == controls[id] {
			continue
		}
		if err := controller.Close(); err != nil && m.logger != nil {
			m.logger.Error("close retired camera controller", "source", id, "error", err)
		}
	}
	// Wait for unregister before reusing a binding, even on a different source.
	for _, t := range old {
		if t.workerStarted && t.done != nil {
			<-t.done
			t.workerStarted = false
		}
	}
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
	stopped := m.transitionTargets(kept, time.Now())
	for _, t := range added {
		if t.active.Load() {
			m.startTarget(t)
		}
	}
	m.routes.Unlock()
	m.waitStoppedTargets(stopped)
	m.ensureScheduleLoopLocked()
	m.log("GB28181 routes reloaded", "retained", len(kept), "retired", len(old), "started", len(added))
	return nil
}

func playbackRoute(channelID, filter string, channels []Channel) status.PlaybackRoute {
	if channelID == "" {
		return status.PlaybackRoute{Filter: filter}
	}
	for _, channel := range channels {
		if channel.ID == channelID {
			return status.PlaybackRoute{Channel: channel.LocalID}
		}
	}
	return status.PlaybackRoute{}
}

func (m *Manager) switchRouteSessions(target *targetState, output *media.Fanout, filter string, channels []Channel, closing []*outputSession) []*outputSession {
	for _, session := range m.dialogs.sessionsForTarget(target) {
		previous, next := target.fanout, output
		if session.channelID != "" {
			previous, next = channelFanout(target.channels, session.channelID), channelFanout(channels, session.channelID)
		}
		if next == nil {
			session.requestClose("reload_channel_removed")
			closing = append(closing, session)
			continue
		}
		route := playbackRoute(session.channelID, filter, channels)
		if previous == next {
			if session.playback != nil {
				session.playback.updateMediaRoute(route)
			}
			continue
		}
		if previous.HasViewerFactory() || next.HasViewerFactory() {
			session.requestClose("reload_viewer_changed")
			closing = append(closing, session)
			continue
		}
		if !session.replaceInput(next, route) {
			target.mediaErrors.Add(1)
			closing = append(closing, session)
			m.log("retained dialog could not switch media branch", "target", target.cfg.ID)
		}
	}
	return closing
}
