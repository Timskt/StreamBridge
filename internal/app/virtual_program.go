package app

import (
	"context"
	"errors"
	"reflect"
	"slices"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
	"streambridge/internal/virtualsource"
)

var ErrProgramRevision = errors.New("virtual program has changed or is not applied")

// File filters belong to the current program slot, independently of the
// channel timeline, encoder format and output sessions. Changing retention
// also leaves the running media path intact.
func sameInputSettings(old, next config.Source) bool {
	if old.VirtualSource == nil || next.VirtualSource == nil ||
		len(old.VirtualSource.Playlist) != len(next.VirtualSource.Playlist) {
		return reflect.DeepEqual(old, next)
	}
	program := *old.VirtualSource
	program.PersistProgress = next.VirtualSource.PersistProgress
	program.Playlist = slices.Clone(program.Playlist)
	for i, item := range next.VirtualSource.Playlist {
		if item.CanRebindProgramFilter(program.Playlist[i]) {
			program.Playlist[i].Filter = item.Filter
			program.Playlist[i].Variables = item.Variables
		}
	}
	old.VirtualSource = &program
	return reflect.DeepEqual(old, next)
}

// ProgramStatus only samples the requested channel. A transport monitor must
// not rescan system resources, other cameras and all active SIP sessions.
func (g *Gateway) ProgramStatus(id string) (string, *status.VirtualProgram) {
	return g.EditorProgramStatus(id, virtualsource.ProgramOperator{})
}

func (g *Gateway) EditorProgramStatus(id string, op virtualsource.ProgramOperator) (string, *status.VirtualProgram) {
	if g == nil || Lite {
		return "", nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	in := g.inputs[id]
	if in == nil || in.virtual == nil || in.ctx.Err() != nil {
		return "", nil
	}
	state, program := in.virtual.ProgramStatus(op)
	in.programCheckpoint.describe(program)
	return state, program
}

// ControlEditorProgram checks the applied branch and destinations as well as
// the playlist. A newly saved protection filter must not control an old feed.
func (g *Gateway) ControlEditorProgram(expected *config.Config, id string, command virtualsource.ProgramCommand) (virtualsource.ProgramResult, error) {
	if g == nil || Lite || expected == nil {
		return virtualsource.ProgramResult{}, virtualsource.ErrProgramUnavailable
	}
	source := programSource(expected, id)
	if source == nil || source.VirtualSource == nil || id == "" {
		return virtualsource.ProgramResult{}, virtualsource.ErrProgramCommand
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cfg == nil || !reflect.DeepEqual(source, programSource(g.cfg, id)) || !sameProgramOutputs(expected, g.cfg, source) {
		return virtualsource.ProgramResult{}, ErrProgramRevision
	}
	program := source.VirtualSource
	for _, item := range program.Playlist {
		if !item.Disabled && (item.Source != "" && !sameProgramPreviewInput(expected, g.cfg, item.Source, item.Filter) ||
			item.Source == "" && !sameProgramFilter(expected, g.cfg, item.Filter)) {
			return virtualsource.ProgramResult{}, ErrProgramRevision
		}
	}
	if program.EndSource != "" && !sameProgramPreviewInput(expected, g.cfg, program.EndSource, program.EndFilter) {
		return virtualsource.ProgramResult{}, ErrProgramRevision
	}
	return g.controlProgramLocked(*source, command)
}

// A destination keeps its filter ID when only the contents of a privacy
// template change. Check the templates used by this channel, including crops.
func sameProgramOutputs(expected, applied *config.Config, source *config.Source) bool {
	for _, target := range source.Targets {
		if !target.Disabled && !sameProgramFilter(expected, applied, target.Filter) {
			return false
		}
	}
	for _, output := range source.RTSPOutputs {
		if !output.Disabled && !sameProgramFilter(expected, applied, output.Filter) {
			return false
		}
	}
	for _, output := range source.SRTOutputs {
		if !output.Disabled && !sameProgramFilter(expected, applied, output.Filter) {
			return false
		}
	}
	for _, output := range source.WHIPOutputs {
		if !output.Disabled && !sameProgramFilter(expected, applied, output.Filter) {
			return false
		}
	}
	for _, channel := range source.VirtualChannels {
		if !channel.Disabled && !sameProgramFilter(expected, applied, channel.Filter) {
			return false
		}
	}
	return true
}

// ControlProgram resolves one-based item indexes against the same playlist the
// operator saw. Configuration reload and command dispatch share the gateway lock.
func (g *Gateway) ControlProgram(expected config.Source, command virtualsource.ProgramCommand) (virtualsource.ProgramResult, error) {
	if g == nil || Lite {
		return virtualsource.ProgramResult{}, virtualsource.ErrProgramUnavailable
	}
	if expected.VirtualSource == nil || expected.ID == "" {
		return virtualsource.ProgramResult{}, virtualsource.ErrProgramCommand
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.controlProgramLocked(expected, command)
}

func (g *Gateway) controlProgramLocked(expected config.Source, command virtualsource.ProgramCommand) (virtualsource.ProgramResult, error) {
	program := expected.VirtualSource.WithDefaults()
	in := g.inputs[expected.ID]
	if in == nil || in.virtual == nil || in.cfg.Disabled != expected.Disabled ||
		!reflect.DeepEqual(in.cfg.VirtualSource, &program) {
		return virtualsource.ProgramResult{}, ErrProgramRevision
	}
	if in.cfg.Disabled || in.ctx.Err() != nil {
		return virtualsource.ProgramResult{}, virtualsource.ErrProgramUnavailable
	}
	return in.virtual.Command(command)
}

// ReserveProgramPreview resolves the exact applied input branch for a cue.
// The channel context expires the preview when that playlist is replaced.
func (g *Gateway) ReserveProgramPreview(configured *config.Config, channelID string, itemIndex int) (media.Subscriber, context.Context, error) {
	if g == nil || Lite {
		return media.Subscriber{}, nil, virtualsource.ErrProgramUnavailable
	}
	if configured == nil || channelID == "" {
		return media.Subscriber{}, nil, virtualsource.ErrProgramCommand
	}
	expected := programSource(configured, channelID)
	if expected == nil || expected.VirtualSource == nil {
		return media.Subscriber{}, nil, virtualsource.ErrProgramCommand
	}
	program := expected.VirtualSource
	g.mu.Lock()
	defer g.mu.Unlock()
	in := g.inputs[channelID]
	if in == nil || in.virtual == nil || in.cfg.Disabled != expected.Disabled ||
		!reflect.DeepEqual(in.cfg.VirtualSource, program) {
		return media.Subscriber{}, nil, ErrProgramRevision
	}
	if in.cfg.Disabled || in.ctx.Err() != nil {
		return media.Subscriber{}, nil, virtualsource.ErrProgramUnavailable
	}
	if itemIndex < 1 || itemIndex > len(program.Playlist) {
		return media.Subscriber{}, nil, virtualsource.ErrProgramCommand
	}
	item := program.Playlist[itemIndex-1]
	if item.Source == "" || item.Disabled {
		return media.Subscriber{}, nil, virtualsource.ErrProgramCommand
	}
	if !sameProgramPreviewInput(configured, g.cfg, item.Source, item.Filter) {
		return media.Subscriber{}, nil, ErrProgramRevision
	}
	preview, ok := in.virtual.ProgramPreviewContext(in.ctx, itemIndex)
	if !ok {
		return media.Subscriber{}, nil, virtualsource.ErrProgramUnavailable
	}
	feed := item.Source
	if item.Filter != "" {
		feed += "/" + item.Filter
	}
	sub, ok := g.subscribeLocked(feed, false, false)
	if !ok {
		return media.Subscriber{}, nil, virtualsource.ErrProgramUnavailable
	}
	return sub, preview, nil
}

func programSource(cfg *config.Config, id string) *config.Source {
	index := slices.IndexFunc(cfg.Sources, func(source config.Source) bool { return source.ID == id })
	if index < 0 {
		return nil
	}
	return &cfg.Sources[index]
}

func sameProgramPreviewInput(expected, applied *config.Config, sourceID, filterID string) bool {
	left, right := programSource(expected, sourceID), programSource(applied, sourceID)
	if left == nil || right == nil || !reflect.DeepEqual(inputSettings(*left), inputSettings(*right)) {
		return false
	}
	if left.Composite != nil {
		for _, id := range left.Composite.Sources {
			before, after := programSource(expected, id), programSource(applied, id)
			if before == nil || after == nil || !reflect.DeepEqual(inputSettings(*before), inputSettings(*after)) {
				return false
			}
		}
	}
	return sameProgramFilter(expected, applied, filterID)
}

func sameProgramFilter(expected, applied *config.Config, filterID string) bool {
	if filterID == "" {
		return true
	}
	filter := func(cfg *config.Config) int {
		return slices.IndexFunc(cfg.Filters, func(filter config.Filter) bool { return filter.ID == filterID })
	}
	prior, current := filter(expected), filter(applied)
	return prior >= 0 && current >= 0 && reflect.DeepEqual(expected.Filters[prior], applied.Filters[current])
}
