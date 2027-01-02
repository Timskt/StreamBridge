package gb28181

import (
	"errors"
	"math/rand/v2"
	"sync/atomic"

	"streambridge/internal/status"
)

const maxPlaybackTargets = 64

var (
	ErrPlaybackCommand     = errors.New("invalid GB playback command")
	ErrPlaybackTarget      = errors.New("unknown or ambiguous GB playback target")
	ErrPlaybackRevision    = errors.New("GB playback revision has changed")
	ErrPlaybackUnavailable = errors.New("GB playback control is unavailable")
	// Keep revisions exact as JavaScript numbers and avoid restarting the
	// sequence at the same value when an operator has an old page open.
	playbackRevisionSeed = rand.Uint64N(1 << 52)
	playbackRevisions    atomic.Uint64
)

type PlaybackTarget struct {
	ID       string `json:"id"`
	DeviceID string `json:"device_id"`
	Revision uint64 `json:"revision"`
}

type PlaybackCommand struct {
	Source  string           `json:"source"`
	Targets []PlaybackTarget `json:"targets"`
	Action  string           `json:"action"`
}

type PlaybackTargetState struct {
	ID       string `json:"id"`
	DeviceID string `json:"device_id"`
	status.GBPlaybackPolicy
}

func newPlaybackPolicy(defaultPaused bool, override string) *status.GBPlaybackPolicy {
	return &status.GBPlaybackPolicy{
		PlaybackRevision:      playbackRevisionSeed + playbackRevisions.Add(1),
		PlaybackOverride:      override,
		PlaybackPausedDefault: defaultPaused,
		PlaybackPaused:        override == "pause" || override == "" && defaultPaused,
	}
}

// PlaybackSelection reads the current revision of one exact target. An
// automatic caller must still submit that revision to SetPlayback, since an
// operator or reload can change the policy between the two calls.
func (m *Manager) PlaybackSelection(source, id, deviceID string) (PlaybackTarget, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if !m.ready {
		return PlaybackTarget{}, ErrPlaybackUnavailable
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var revision uint64
	for _, target := range m.targets {
		if target.sourceID != source || target.cfg.ID != id || target.cfg.DeviceID != deviceID {
			continue
		}
		if revision != 0 {
			return PlaybackTarget{}, ErrPlaybackTarget
		}
		revision = target.playbackPolicy.Load().PlaybackRevision
	}
	if revision == 0 {
		return PlaybackTarget{}, ErrPlaybackTarget
	}
	return PlaybackTarget{ID: id, DeviceID: deviceID, Revision: revision}, nil
}

// SetPlayback validates every selection before changing the batch. The
// lifecycle lock makes the target set stable through configuration reloads.
func (m *Manager) SetPlayback(command PlaybackCommand) ([]PlaybackTargetState, error) {
	if command.Source == "" || len(command.Targets) == 0 || len(command.Targets) > maxPlaybackTargets {
		return nil, ErrPlaybackCommand
	}
	var override string
	switch command.Action {
	case "pause", "resume":
		override = command.Action
	case "reset":
	default:
		return nil, ErrPlaybackCommand
	}
	type key struct{ id, device string }
	indices := make(map[key]int, len(command.Targets))
	for i, target := range command.Targets {
		k := key{target.ID, target.DeviceID}
		if _, exists := indices[k]; exists || target.ID == "" || target.DeviceID == "" || target.Revision == 0 {
			return nil, ErrPlaybackCommand
		}
		indices[k] = i
	}
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	if !m.ready {
		return nil, ErrPlaybackUnavailable
	}
	selected := make([]*targetState, len(command.Targets))
	for _, target := range m.targets {
		if target.sourceID != command.Source {
			continue
		}
		if i, ok := indices[key{target.cfg.ID, target.cfg.DeviceID}]; ok {
			if selected[i] != nil {
				return nil, ErrPlaybackTarget
			}
			selected[i] = target
		}
	}
	for i, target := range selected {
		if target == nil {
			return nil, ErrPlaybackTarget
		}
		if target.playbackPolicy.Load().PlaybackRevision != command.Targets[i].Revision {
			return nil, ErrPlaybackRevision
		}
	}
	result := make([]PlaybackTargetState, len(selected))
	var closing []*outputSession
	m.routes.Lock()
	for i, target := range selected {
		closing = m.updatePlaybackPolicy(target, target.playbackPolicy.Load().PlaybackPausedDefault, override, closing)
		result[i] = PlaybackTargetState{ID: target.cfg.ID, DeviceID: target.cfg.DeviceID, GBPlaybackPolicy: *target.playbackPolicy.Load()}
	}
	m.routes.Unlock()
	for _, session := range closing {
		session.close()
	}
	return result, nil
}

// Requires the lifecycle and route locks. An INVITE cannot get past the
// policy check while sessions from the preceding policy are being retired.
func (m *Manager) updatePlaybackPolicy(target *targetState, defaultPaused bool, override string, closing []*outputSession) []*outputSession {
	previous := target.playbackPolicy.Load()
	if previous.PlaybackPausedDefault == defaultPaused && previous.PlaybackOverride == override {
		return closing
	}
	next := newPlaybackPolicy(defaultPaused, override)
	target.playbackPolicy.Store(next)
	if next.PlaybackPaused && !previous.PlaybackPaused {
		start := len(closing)
		closing = m.dialogs.detachTargetSessions(target, closing)
		for _, session := range closing[start:] {
			session.requestClose("playback_paused")
		}
	}
	return closing
}
