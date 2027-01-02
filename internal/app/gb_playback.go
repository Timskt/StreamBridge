package app

import (
	"streambridge/internal/gb28181"
	"streambridge/internal/status"
)

type GBPlaybackCommand = gb28181.PlaybackCommand
type GBPlaybackTarget = gb28181.PlaybackTarget
type GBPlaybackTargetState = gb28181.PlaybackTargetState

var (
	ErrGBPlaybackCommand     = gb28181.ErrPlaybackCommand
	ErrGBPlaybackTarget      = gb28181.ErrPlaybackTarget
	ErrGBPlaybackRevision    = gb28181.ErrPlaybackRevision
	ErrGBPlaybackUnavailable = gb28181.ErrPlaybackUnavailable
)

// GBPlaybackSelection resolves one target in the current gateway, bypassing
// the cached status snapshot so workflow commands use the live revision.
func (g *Gateway) GBPlaybackSelection(source, id, deviceID string) (GBPlaybackTarget, error) {
	if g == nil {
		return GBPlaybackTarget{}, ErrGBPlaybackUnavailable
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.manager == nil {
		return GBPlaybackTarget{}, ErrGBPlaybackUnavailable
	}
	return g.manager.PlaybackSelection(source, id, deviceID)
}

// SetGBPlayback overrides media admission on existing GB registrations.
// The saved default remains part of the gateway configuration.
func (g *Gateway) SetGBPlayback(command GBPlaybackCommand) ([]GBPlaybackTargetState, error) {
	if g == nil {
		return nil, ErrGBPlaybackUnavailable
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.manager == nil {
		return nil, ErrGBPlaybackUnavailable
	}
	return g.manager.SetPlayback(command)
}

// SamplePlaybackTCP inspects one authorized playback row. Ordinary monitor
// updates never query sockets, and the gateway lock never spans a system call.
func (g *Gateway) SamplePlaybackTCP(row *status.Playback) *status.TCPObservation {
	var manager *gb28181.Manager
	if g != nil {
		g.mu.Lock()
		manager = g.manager
		g.mu.Unlock()
	}
	return manager.SamplePlaybackTCP(row)
}
