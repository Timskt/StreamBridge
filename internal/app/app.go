package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"streambridge/internal/composite"
	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/filter"
	"streambridge/internal/gb28181"
	"streambridge/internal/media"
	"streambridge/internal/mqttclient"
	"streambridge/internal/recording"
	"streambridge/internal/rtspout"
	"streambridge/internal/secrets"
	"streambridge/internal/source"
	"streambridge/internal/srtout"
	"streambridge/internal/status"
	"streambridge/internal/virtualsource"
	"streambridge/internal/webhook"
	"streambridge/internal/whipout"
)

// sipgo logs the full datagram and may quote the start line on parse errors.
func redactLogAttr(_ []string, attr slog.Attr) slog.Attr {
	switch strings.ToLower(attr.Key) {
	case "data", "authorization", "proxy-authorization", "password":
		return slog.Attr{}
	case "error":
		if err, ok := attr.Value.Any().(error); ok {
			if strings.HasPrefix(err.Error(), "transmission beginning ") || strings.Contains(strings.ToLower(err.Error()), "authorization:") {
				return slog.String(attr.Key, "invalid SIP message")
			}
			return slog.String(attr.Key, secrets.RedactRTSPError(err, ""))
		}
	}
	return attr
}

type Options struct {
	Serve                      func(context.Context, *Gateway) error
	ValidateWorkflowDeployment func(*config.Config) error
	WebhookSpool               string
	WatchPath                  string
	DiagnosticsFile            string
	ConfigFile                 string
	WebCodeFile                string
	WebReadOnlyCodeFile        string
	WebAccountsFile            string
	LogFile                    string
	LogMaxMiB                  int
	LogFiles                   int
	StallSeconds               int64
}

type Gateway struct {
	mu                         sync.Mutex
	appearanceVariables        map[string]AppearanceValue // only keys referenced by the active configuration
	appearanceCheckpoints      appearanceCheckpointStore
	overlayMu                  sync.Mutex
	resources                  resourceCache
	lastRevision               [sha256.Size]byte
	watchUpdates               chan struct{}
	validateWorkflowDeployment func(*config.Config) error
	workflowDeploymentRejected bool
	lastAlerts                 map[status.Alert]struct{}
	ctx                        context.Context
	manager                    *gb28181.Manager
	level                      *slog.LevelVar
	cfg                        *config.Config
	inputs                     map[string]*input
	rtsp                       *rtspout.Server
	mqtt                       *mqttclient.Client
	mqttClients                []*mqttclient.Client
	mqttWorkflow               *mqttWorkflowInput
	webhookRoot                *os.Root
	webhook                    *webhook.Client
	webhooks                   []*webhook.Client
	filterLimiter              *filter.Limiter
	enhancementBaseline        enhancementBaselineStore
	Monitor                    *status.Monitor
}

type input struct {
	virtualMu         sync.RWMutex
	cfg               config.Source
	source            *source.RTSPSource
	virtual           *virtualsource.Source
	programCheckpoint *programCheckpointBinding
	composite         *composite.Source
	feeds             map[string]*media.Fanout
	stopComposite     context.CancelFunc
	control           control.PTZ
	recorder          *recording.Recorder
	recordingConfig   config.RecordingConfig
	ctx               context.Context
	cancel            context.CancelFunc
	done              chan struct{}
	variants          map[string]*variant
	virtuals          map[string]*variant
	virtualChannels   []config.VirtualChannel
	virtualRecorders  map[string]*recording.Recorder
	srtOutputs        map[string]*srtout.Output
	whipOutputs       map[string]*whipout.Output
}

type RecordingStatus struct {
	Enabled        bool   `json:"enabled"`
	EventEnabled   bool   `json:"event_enabled"`
	RingBytes      int64  `json:"ring_bytes"`
	BytesOnDisk    int64  `json:"bytes_on_disk"`
	LoopSegments   uint64 `json:"loop_segments"`
	EventFiles     uint64 `json:"event_files"`
	RingOverflows  uint64 `json:"ring_overflows"`
	QueueOverflows uint64 `json:"queue_overflows"`
	FailedSegments uint64 `json:"failed_segments"`
	FailedEvents   uint64 `json:"failed_events"`
	ErrorCount     uint64 `json:"error_count"`
}

func prepareInput(ctx context.Context, c config.Source) (*input, error) {
	var controller control.PTZ
	if !c.Disabled && c.ONVIF.Endpoint != "" {
		var err error
		controller, err = newController(c.ONVIF)
		if err != nil {
			return nil, fmt.Errorf("create ONVIF controller for source %q: %w", c.ID, err)
		}
	}
	fanout := newFanout(c, false)
	rtsp := &source.RTSPSource{
		Generation: status.NewGeneration(), ID: c.ID, URL: c.URL, BackupURL: c.BackupURL, Fanout: fanout, Logger: slog.Default(),
		MinDelay: c.Reconnect.MinDelay, MaxDelay: c.Reconnect.MaxDelay, Transport: c.RTSPTransport, ListenIP: c.RTSPListenIP,
		OnDemand: c.OnDemand, IdleTimeout: time.Duration(c.IdleTimeoutSecs) * time.Second,
		ReadTimeout:          time.Duration(c.ReadTimeoutSecs) * time.Second,
		PrimaryProbeInterval: time.Duration(c.PrimaryProbeSecs) * time.Second, PSMuxRateKbps: c.PSMuxRateKbps,
		KeyframeRequest: c.KeyframeRequest,
	}
	if !c.Disabled && c.History.Enabled {
		rtsp.History = media.NewHistoryRing(media.HistoryLimits{
			MaxAge:    time.Duration(c.History.Seconds) * time.Second,
			MaxBytes:  c.History.MaxMiB * 1024 * 1024,
			MaxFrames: c.History.MaxFrames,
		})
	}
	run, cancel := context.WithCancel(ctx)
	in := &input{cfg: c, control: controller, source: rtsp, ctx: run, cancel: cancel, done: make(chan struct{}), variants: make(map[string]*variant), virtuals: make(map[string]*variant), srtOutputs: make(map[string]*srtout.Output), whipOutputs: make(map[string]*whipout.Output)}
	if c.VirtualSource != nil {
		in.virtual = virtualsource.New(c, rtsp.Generation, fanout, rtsp.History)
		if c.VirtualSource.Clock == "viewer" {
			fanout.SetViewerFactory(c.VirtualSource.WithDefaults().Audio, in.virtual.NewViewer, c.VirtualSource.VideoCodec)
		}
	}
	if !c.Disabled && c.Composite != nil {
		in.composite = composite.New(c.ID, fanout)
	}
	return in, nil
}

func (i *input) snapshot() status.Source {
	i.virtualMu.RLock()
	defer i.virtualMu.RUnlock()
	var snapshot status.Source
	if i.composite != nil {
		snapshot = i.composite.Snapshot()
	} else if i.virtual != nil {
		snapshot = i.virtual.Snapshot()
		i.programCheckpoint.describe(snapshot.VirtualProgram)
	} else {
		snapshot = i.source.Snapshot()
	}
	if i.cfg.Disabled {
		snapshot.State = "disabled"
	}
	for _, channel := range i.virtualChannels {
		entry := status.VirtualChannel{ID: channel.ID, Name: channel.Name, ChannelID: channel.ChannelID, Filter: channel.Filter, X: channel.X, Y: channel.Y, Width: channel.Width, Height: channel.Height, OutputWidth: channel.OutputWidth, OutputHeight: channel.OutputHeight, Recording: channel.Recording.Enabled()}
		entry.Disabled = i.cfg.Disabled || channel.Disabled
		if entry.Disabled {
			entry.Recording = false
		}
		if v := i.virtuals[channel.ID]; v != nil {
			entry.Active = v.output.Active()
			if pts, ok := v.output.LastPTS(); ok {
				entry.PTS90k = pts
			}
		}
		snapshot.VirtualChannels = append(snapshot.VirtualChannels, entry)
	}
	return snapshot
}

// Bind after all inputs are staged so declaration order does not matter.
// Camera replacements keep the tiled output and its downstream dialogs.
func (i *input) bindComposite(inputs map[string]*input, limiter *filter.Limiter) {
	feeds := make(map[string]*media.Fanout, len(i.cfg.Composite.Sources))
	for _, name := range i.cfg.Composite.Sources {
		feeds[name] = inputs[name].source.Fanout
	}
	if maps.Equal(feeds, i.feeds) {
		return
	}
	if i.stopComposite != nil {
		i.stopComposite()
		<-i.done
		i.source.Fanout.Flush()
		i.done = make(chan struct{})
	}
	ctx, cancel := context.WithCancel(i.ctx)
	i.stopComposite, i.feeds = cancel, feeds
	go func() {
		defer close(i.done)
		i.composite.Run(ctx, *i.cfg.Composite, feeds, limiter)
	}()
}

func (i *input) start() {
	go func() {
		defer close(i.done)
		var err error
		if i.virtual != nil {
			err = i.virtual.Run(i.ctx)
		} else {
			err = i.source.Run(i.ctx)
		}
		if err != nil && i.ctx.Err() == nil {
			slog.Error("source exited", "source", i.source.ID, "error", err)
		}
	}()
}

func (i *input) videoContinuity() time.Time {
	if i.virtual != nil {
		return i.virtual.VideoContinuity()
	}
	return i.source.VideoContinuity()
}

func (i *input) videoSize() (int, int) {
	if i.virtual != nil {
		return i.virtual.VideoSize()
	}
	return i.source.VideoSize()
}

func (i *input) closeControl() {
	if i.control != nil {
		if err := i.control.Close(); err != nil {
			slog.Error("close retired camera controller", "source", i.cfg.ID, "error", err)
		}
	}
}

func (g *Gateway) Preview(id string) (media.Subscriber, bool) {
	return g.subscribe(id, false, true)
}

func (g *Gateway) Units(id string) (media.Subscriber, bool) {
	return g.subscribe(id, true, true)
}

// SourceHistory returns bounded metadata for an encoded source history cache.
// Payloads remain private to the media worker. Callers can use the returned
// timing and keyframe index to request a later replay path without exposing
// camera bytes through the status API.
type HistoryFrame struct {
	Codec          string `json:"codec"`
	PTS90k         int64  `json:"pts_90k"`
	DTS90k         int64  `json:"dts_90k"`
	Random         bool   `json:"random"`
	Discontinuity  bool   `json:"discontinuity,omitempty"`
	Bytes          int    `json:"bytes"`
	ReceivedUnix   int64  `json:"received_unix,omitempty"`
	ReceivedUnixMS int64  `json:"received_unix_ms,omitempty"`
}

// ErrHistoryReplayLimit reports that a bounded historical PS export would
// exceed the configured response budget. The caller can surface this as a
// retryable 413 without exposing any camera payload.
var ErrHistoryReplayLimit = errors.New("source history replay exceeds the response limit")

// The encoded PS includes headers beyond the raw snapshot byte budget.
type historyPSBuffer struct {
	data  bytes.Buffer
	limit int
}

func (b *historyPSBuffer) Write(payload []byte) (int, error) {
	if len(payload) > b.limit-b.data.Len() {
		return 0, ErrHistoryReplayLimit
	}
	return b.data.Write(payload)
}

// SourceHistoryUnits returns an owned, keyframe-aligned snapshot of the
// optional source history cache. It is intentionally separate from the
// metadata method so callers that need a replay can still keep the status API
// payload-free.
func (g *Gateway) SourceHistoryUnits(sourceID string, since time.Time) ([]media.AccessUnit, bool) {
	return g.SourceHistoryUnitsRange(sourceID, since, time.Time{})
}

// SourceHistoryUnitsRange returns a keyframe-aligned snapshot bounded by both
// capture times. A zero end leaves the range open for existing callers.
func (g *Gateway) SourceHistoryUnitsRange(sourceID string, since, until time.Time) ([]media.AccessUnit, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.inputs == nil {
		return nil, false
	}
	in := g.inputs[sourceID]
	if in == nil || in.source == nil || in.source.History == nil {
		return nil, false
	}
	return in.source.History.SnapshotRange(since, until), true
}

func (g *Gateway) SourceHistoryUnitsRangeLimited(sourceID string, since, until time.Time, maxBytes int) ([]media.AccessUnit, bool, error) {
	if maxBytes <= 0 {
		return nil, false, ErrHistoryReplayLimit
	}
	g.mu.Lock()
	var history *media.HistoryRing
	if in := g.inputs[sourceID]; in != nil && in.source != nil {
		history = in.source.History
	}
	g.mu.Unlock()
	if history == nil {
		return nil, false, nil
	}
	units, fits := history.SnapshotRangeLimited(since, until, maxBytes)
	if !fits {
		return nil, true, ErrHistoryReplayLimit
	}
	return units, true, nil
}

// SourceHistoryPS muxes a bounded, keyframe-aligned history snapshot into a
// standalone MPEG program stream. The returned bytes are independently owned
// and contain no more than maxBytes. Empty history is a successful empty
// result, while a missing/disabled source returns ok=false.
func (g *Gateway) SourceHistoryPS(sourceID string, since time.Time, maxBytes int) ([]byte, bool, error) {
	return g.SourceHistoryPSRange(sourceID, since, time.Time{}, maxBytes)
}

// SourceHistoryPSRange exports one bounded time-shift window as MPEG-PS. The
// interval is inclusive, starts at the next retained random-access frame, and
// keeps the response and temporary snapshot within maxBytes.
func (g *Gateway) SourceHistoryPSRange(sourceID string, since, until time.Time, maxBytes int) ([]byte, bool, error) {
	if maxBytes <= 0 {
		return nil, false, ErrHistoryReplayLimit
	}
	g.mu.Lock()
	var history *media.HistoryRing
	if in := g.inputs[sourceID]; in != nil && in.source != nil {
		history = in.source.History
	}
	g.mu.Unlock()
	if history == nil {
		return nil, false, nil
	}
	units, fits := history.SnapshotRangeLimited(since, until, maxBytes)
	if !fits {
		return nil, true, ErrHistoryReplayLimit
	}
	if len(units) == 0 {
		return nil, true, nil
	}
	var videoCodec, audioCodec media.Codec
	for _, unit := range units {
		if unit.IsVideo() {
			if videoCodec != "" && videoCodec != unit.Codec {
				return nil, true, errors.New("history window changes video codec")
			}
			videoCodec = unit.Codec
		}
		if unit.IsAudio() {
			if audioCodec != "" && audioCodec != unit.Codec {
				return nil, true, errors.New("history window changes audio codec")
			}
			audioCodec = unit.Codec
		}
	}
	if videoCodec == "" {
		return nil, true, nil
	}
	muxer, err := media.NewProgramMuxer(videoCodec, audioCodec)
	if err != nil {
		return nil, true, fmt.Errorf("create history PS muxer: %w", err)
	}
	output := historyPSBuffer{limit: maxBytes}
	for _, unit := range units {
		if err := muxer.WriteUnit(&output, unit); err != nil {
			if err == ErrHistoryReplayLimit {
				return nil, true, err
			}
			return nil, true, fmt.Errorf("mux history unit: %w", err)
		}
	}
	return output.data.Bytes(), true, nil
}

func (g *Gateway) SourceHistory(sourceID string, since time.Time) ([]HistoryFrame, bool) {
	return g.SourceHistoryRange(sourceID, since, time.Time{})
}

func (g *Gateway) SourceHistoryRange(sourceID string, since, until time.Time) ([]HistoryFrame, bool) {
	g.mu.Lock()
	var history *media.HistoryRing
	if in := g.inputs[sourceID]; in != nil && in.source != nil {
		history = in.source.History
	}
	g.mu.Unlock()
	if history == nil {
		return nil, false
	}
	metadata := history.MetadataRange(since, until)
	frames := make([]HistoryFrame, 0, len(metadata))
	for _, entry := range metadata {
		frame := HistoryFrame{Codec: string(entry.Codec), PTS90k: entry.PTS90k, DTS90k: entry.DTS90k,
			Random: entry.Random, Discontinuity: entry.Discontinuity, Bytes: entry.Bytes}
		if !entry.Received.IsZero() {
			frame.ReceivedUnix = entry.Received.Unix()
			frame.ReceivedUnixMS = entry.Received.UnixMilli()
		}
		frames = append(frames, frame)
	}
	return frames, true
}

// ReservePreview counts each viewer against max_sessions. Shared JPEG
// readers activate only one reservation so the camera sees one PS queue.
func (g *Gateway) ReservePreview(id string) (media.Subscriber, bool) {
	return g.subscribe(id, false, false)
}

func (g *Gateway) subscribe(id string, units, start bool) (media.Subscriber, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.subscribeLocked(id, units, start)
}

func (g *Gateway) subscribeLocked(id string, units, start bool) (media.Subscriber, bool) {
	name, virtualID, virtual := strings.Cut(id, "#")
	if virtual {
		in := g.inputs[name]
		if in == nil || in.ctx.Err() != nil {
			return media.Subscriber{}, false
		}
		in.virtualMu.RLock()
		v := in.virtuals[virtualID]
		in.virtualMu.RUnlock()
		return virtualChannelSubscriber(v, units, start)
	}
	name, filterID, filtered := strings.Cut(id, "/")
	in := g.inputs[name]
	if in == nil || in.cfg.Disabled || in.ctx.Err() != nil || in.source.Fanout.HasViewerFactory() {
		return media.Subscriber{}, false
	}
	fanout, ctx := in.source.Fanout, in.ctx
	if filtered {
		if g.filterDependencyLimited(in) {
			return media.Subscriber{}, false
		}
		v := in.variants[filterID]
		if v == nil {
			for _, spec := range g.cfg.Filters {
				if spec.ID == filterID {
					v = newVariant(in)
					if err := v.apply(g, in, spec); err != nil {
						v.cancel()
						return media.Subscriber{}, false
					}
					in.variants[filterID] = v
					break
				}
			}
		}
		if v == nil {
			return media.Subscriber{}, false
		}
		fanout, ctx = v.output, v.ctx
	}
	if units {
		return fanout.SubscribeUnits(ctx)
	}
	sub, ok := fanout.Reserve(ctx)
	if ok && start {
		sub.Start()
	}
	return sub, ok
}

var ErrRestart = errors.New("listener or GB mode changed, restart required")

func (g *Gateway) Reload(data []byte) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reload(data, false)
}

// ConfigSnapshot returns the immutable configuration revision used by the
// running gateway. Callers may compare it but must not modify its nested slices.
func (g *Gateway) ConfigSnapshot() (config.Config, bool) {
	if g == nil {
		return config.Config{}, false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cfg == nil {
		return config.Config{}, false
	}
	return *g.cfg, true
}

// ActiveAssetFiles includes files still needed by a finite activation after
// its configured reference and even its rollback history have moved on.
func (g *Gateway) ActiveAssetFiles() []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.activeAssetFiles()
}

// Gateway.mu serializes updates of both the shared and virtual renditions.
func (g *Gateway) activeAssetFiles() []string {
	files := make(map[string]struct{})
	collect := func(v *variant) {
		if name := v.pinnedVideoFile(); name != "" {
			files[name] = struct{}{}
		}
		for _, layer := range v.applied.Layers {
			if layer.Disabled {
				continue
			}
			if layer.File != "" {
				files[layer.File] = struct{}{}
			}
			if layer.Font != "" {
				files[layer.Font] = struct{}{}
			}
		}
	}
	for _, in := range g.inputs {
		if in.cfg.VirtualSource != nil {
			for _, name := range in.cfg.VirtualSource.AssetFiles() {
				files[name] = struct{}{}
			}
		}
		for _, v := range in.variants {
			collect(v)
		}
		for _, v := range in.virtuals {
			collect(v)
		}
	}
	return slices.Sorted(maps.Keys(files))
}

// RemoveAssetIfUnused keeps configuration reloads serialized with an asset
// removal. The callback runs while the gateway config lock is held, so a new
// filter or branding reference cannot become active between the check and
// deleting the file.
func (g *Gateway) RemoveAssetIfUnused(name string, remove func() error) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.cfg != nil && g.cfg.ReferencesAsset(name) {
		return false, nil
	}
	for _, file := range g.activeAssetFiles() {
		if strings.EqualFold(file, name) {
			return false, nil
		}
	}
	if remove == nil {
		return false, errors.New("asset removal callback is missing")
	}
	return true, remove()
}

// The editor and watcher must share the last attempted revision. Otherwise
// restoring A after a manual A -> B change between polls can leave B live.
func (g *Gateway) reload(data []byte, onlyChanged bool) error {
	revision := sha256.Sum256(data)
	if onlyChanged && revision == g.lastRevision {
		return nil
	}
	g.lastRevision = revision
	cfg, err := config.Parse(data)
	if err != nil {
		return err
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if RequiresRestart(g.cfg, cfg) {
		return ErrRestart
	}
	if err := g.preflightWorkflowDeployment(cfg); err != nil {
		return err
	}
	if reflect.DeepEqual(cfg, g.cfg) {
		return nil
	}
	return g.configureLocked(cfg)
}

// Initial configuration can already arm the director and delivery watchers.
// Keep their callbacks behind the same publication boundary as live reload.
func (g *Gateway) configure(cfg *config.Config) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.configureLocked(cfg)
}

// Stage all inputs before touching live SIP routes. Removing targets from the
// input comparison keeps the camera, its muxer and existing fanout intact.
func (g *Gateway) configureLocked(cfg *config.Config) (err error) {
	if err := g.ctx.Err(); err != nil {
		return err
	}
	if err := CheckFeatures(cfg); err != nil {
		return err
	}
	if g.filterLimiter == nil {
		g.filterLimiter = filter.NewLimiter(cfg.FilterMaxWorkers)
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		return fmt.Errorf("configure log level: %w", err)
	}
	startIntegrations, err := g.prepareIntegrations(cfg)
	if err != nil {
		return err
	}
	next := make(map[string]*input, len(cfg.Sources))
	var bindings []gb28181.Binding
	var routes []rtspout.Route
	plans := make(map[*input]map[string]*variant)
	virtualPlans := make(map[*input]map[string]*variant)
	recorderPlans := make(map[*input]*recording.Recorder)
	virtualRecorders := make(map[*input]map[string]*recording.Recorder)
	srtPlans := make(map[*input]map[string]*srtout.Output)
	whipPlans := make(map[*input]map[string]*whipout.Output)
	// Endpoints are globally unique in a validated config. Keep their
	// connection independent of the source and rendition worker lifetime.
	oldSRT := make(map[string]*srtout.Output)
	oldWHIP := make(map[string]*whipout.Output)
	for _, in := range g.inputs {
		maps.Copy(oldSRT, in.srtOutputs)
		maps.Copy(oldWHIP, in.whipOutputs)
	}
	var startPublishers []func()
	type publisher interface{ ReplaceBinding(*media.Fanout, string) }
	type publisherBinding struct {
		input *media.Fanout
		id    string
	}
	rebind := make(map[publisher]publisherBinding)
	specs := make(map[string]config.Filter, len(cfg.Filters))
	for _, spec := range cfg.Filters {
		specs[spec.ID] = spec
	}
	var added []*input
	var reservations []*recording.Reservation
	var applyVariants []func(time.Time)
	stageVariant := func(v *variant, in *input, spec config.Filter, scope appearanceCheckpointScope) error {
		apply, err := v.prepareConfiguration(g, in, spec, cfg, scope)
		if err != nil {
			return err
		}
		if apply != nil {
			applyVariants = append(applyVariants, apply)
		}
		return nil
	}
	defer func() {
		if err != nil {
			for _, reservation := range reservations {
				reservation.Cancel()
			}
			for in, plan := range virtualPlans {
				for id, v := range plan {
					if v != in.virtuals[id] {
						v.close()
					}
				}
			}
			for in, plan := range plans {
				for id, v := range plan {
					if v != in.variants[id] {
						v.close()
					}
				}
			}
			for _, in := range added {
				in.cancel()
				in.closeRecorder()
				in.closeControl()
			}
		}
	}()
	disabledSources := disabledInputs(cfg.Sources)
	for _, c := range cfg.Sources {
		targets := c.Targets
		outputs := c.RTSPOutputs
		srtOutputs := c.SRTOutputs
		whipOutputs := c.WHIPOutputs
		channels := c.VirtualChannels
		recordingSpec := c.Recording
		c = inputSettings(c)
		c.Disabled = disabledSources[c.ID]
		in := g.inputs[c.ID]
		if in == nil || !sameInputSettings(in.cfg, c) {
			in, err = prepareInput(g.ctx, c)
			if err != nil {
				return err
			}
			added = append(added, in)
		}
		if !c.Disabled && recordingSpec.Enabled() {
			recorder := in.recorder
			if recorder == nil {
				pending, err := prepareRecorder(in.ctx, in.source.Fanout, filepath.Join(recordingSpec.Directory, c.ID), recordingSpec)
				if err != nil {
					return fmt.Errorf("start recording for source %q: %w", c.ID, err)
				}
				reservations = append(reservations, pending)
				recorder = pending.Recorder
			}
			recorderPlans[in] = recorder
		}
		next[c.ID] = in
		plan := make(map[string]*variant)
		plans[in] = plan
		virtualPlan := make(map[string]*variant, len(channels))
		virtualPlans[in] = virtualPlan
		recorders := make(map[string]*recording.Recorder)
		virtualRecorders[in] = recorders
		for _, channel := range channels {
			if c.Disabled || channel.Disabled {
				continue
			}
			base := config.Filter{ID: "virtual-" + c.ID + "-" + channel.ID}
			if channel.Filter != "" {
				var ok bool
				base, ok = specs[channel.Filter]
				if !ok {
					return fmt.Errorf("source %q virtual channel %q references unknown filter %q", c.ID, channel.ID, channel.Filter)
				}
			}
			virtualSpec, specErr := virtualChannelSpec(c.ID, channel, base)
			if specErr != nil {
				return specErr
			}
			in.virtualMu.RLock()
			v := in.virtuals[channel.ID]
			in.virtualMu.RUnlock()
			if v == nil {
				v = newVariant(in)
			}
			virtualPlan[channel.ID] = v
			if err = stageVariant(v, in, virtualSpec, appearanceCheckpointScope{Source: c.ID, Channel: channel.ID, Filter: channel.Filter}); err != nil {
				return err
			}
			if channel.Recording.Enabled() {
				recorder := in.virtualRecorders[channel.ID]
				if recorder == nil {
					directory := filepath.Join(channel.Recording.Directory, c.ID+"#"+channel.ID)
					pending, err := prepareRecorder(v.ctx, v.output, directory, channel.Recording)
					if err != nil {
						return fmt.Errorf("start recording for virtual channel %q: %w", c.ID+"#"+channel.ID, err)
					}
					reservations = append(reservations, pending)
					recorder = pending.Recorder
				}
				recorders[channel.ID] = recorder
			}
			for _, output := range channel.RTSPOutputs {
				if !output.Disabled {
					routes = append(routes, rtspout.Route{Config: output, Input: v.output})
				}
			}
		}
		for id, v := range in.variants {
			if _, ok := specs[id]; ok {
				plan[id] = v
			}
		}
		b := gb28181.Binding{ID: c.ID, Fanout: in.source.Fanout, Control: in.control, Snapshot: in.snapshot, Targets: pausedTargets(targets, c.Disabled), Outputs: make(map[string]*media.Fanout)}
		if len(channels) > 0 {
			b.Channels = make(map[string]gb28181.Channel, len(channels))
			for _, channel := range channels {
				entry := gb28181.Channel{ID: channel.ChannelID, Name: channel.Name, LocalID: channel.ID, Disabled: c.Disabled || channel.Disabled}
				if v := virtualPlan[channel.ID]; v != nil {
					entry.Fanout = v.output
				}
				b.Channels[channel.ID] = entry
			}
		}
		assign := func(name string) *media.Fanout {
			if name == "" {
				return b.Fanout
			}
			if plan[name] == nil {
				plan[name] = newVariant(in)
			}
			b.Outputs[name] = plan[name].output
			return b.Outputs[name]
		}
		for _, t := range b.Targets {
			if !t.Disabled {
				assign(t.Filter)
			}
		}
		for _, o := range outputs {
			if c.Disabled || o.Disabled {
				continue
			}
			fanout := assign(o.Filter)
			routes = append(routes, rtspout.Route{Config: o, Input: fanout})
		}
		srtPlan := make(map[string]*srtout.Output)
		srtPlans[in] = srtPlan
		for _, output := range srtOutputs {
			if c.Disabled || output.Disabled {
				continue
			}
			fanout := assign(output.Filter)
			if current := oldSRT[output.URL]; current != nil {
				srtPlan[output.URL] = current
				rebind[current] = publisherBinding{input: fanout, id: output.ID}
				continue
			}
			start, err := srtout.Prepare(g.ctx, fanout, output.URL, output.ID)
			if err != nil {
				return err
			}
			startPublishers = append(startPublishers, func() { srtPlan[output.URL] = start() })
		}
		whipPlan := make(map[string]*whipout.Output)
		whipPlans[in] = whipPlan
		for _, output := range whipOutputs {
			if c.Disabled || output.Disabled {
				continue
			}
			fanout := assign(output.Filter)
			if current := oldWHIP[output.URL]; current != nil {
				whipPlan[output.URL] = current
				rebind[current] = publisherBinding{input: fanout, id: output.ID}
				continue
			}
			start, err := whipout.Prepare(g.ctx, fanout, output.URL, output.ID)
			if err != nil {
				return err
			}
			startPublishers = append(startPublishers, func() { whipPlan[output.URL] = start() })
		}
		bindings = append(bindings, b)
		for _, channel := range channels {
			v := virtualPlan[channel.ID]
			if len(channel.Targets) == 0 {
				continue
			}
			channelBinding := gb28181.Binding{ID: c.ID + "#" + channel.ID, Snapshot: virtualSourceSnapshot(v), Targets: pausedTargets(channel.Targets, v == nil)}
			if v != nil {
				channelBinding.Fanout = v.output
			}
			bindings = append(bindings, channelBinding)
		}
	}
	programFeeds := make(map[*input]map[string]*media.Fanout)
	for _, in := range next {
		if in.virtual == nil || in.cfg.Disabled {
			continue
		}
		// Resolve after all plans exist, including when a channel precedes
		// its live inputs or is the sole consumer of a named rendition.
		for sourceID, filterID := range in.cfg.VirtualSource.LiveInputs() {
			upstream := next[sourceID]
			if upstream == nil || upstream.cfg.Disabled || upstream.virtual != nil {
				return fmt.Errorf("invalid live input %q for program %q", sourceID, in.cfg.ID)
			}
			key, feed := sourceID, upstream.source.Fanout
			if filterID != "" {
				if _, found := specs[filterID]; !found {
					return fmt.Errorf("unknown program filter %q for %q", filterID, sourceID)
				}
				plan := plans[upstream]
				if plan[filterID] == nil {
					plan[filterID] = newVariant(upstream)
				}
				key += "/" + filterID
				feed = plan[filterID].output
			}
			if programFeeds[in] == nil {
				programFeeds[in] = make(map[string]*media.Fanout)
			}
			programFeeds[in][key] = feed
		}
	}
	for in, plan := range plans {
		for id, v := range plan {
			if err := stageVariant(v, in, specs[id], appearanceCheckpointScope{Source: in.cfg.ID, Filter: id}); err != nil {
				return err
			}
		}
	}
	// Reserve the listener and validate the entire GB route table before
	// touching active renditions. New subscribers must see the committed
	// privacy graph, including dependent composites and program feeds.
	commitMedia := func() error {
		for _, reservation := range reservations {
			if err := reservation.Recover(); err != nil {
				return fmt.Errorf("recover recording storage: %w", err)
			}
		}
		now := time.Now()
		if g.cfg != nil {
			g.cancelChangedOutputMotions(cfg, now)
		}
		g.stageAppearanceCheckpoints()
		for _, apply := range applyVariants {
			apply(now)
		}
		for _, source := range cfg.Sources {
			in := next[source.ID]
			if in.composite != nil {
				in.bindComposite(next, g.filterLimiter)
			}
			if in.virtual != nil {
				in.virtual.SetInputs(programFeeds[in])
				in.virtual.SetProgramFilters(source.VirtualSource.Playlist, specs)
				in.cfg.VirtualSource = source.VirtualSource
			}
		}
		for _, reservation := range reservations {
			reservation.Activate()
		}
		reservations = nil
		return nil
	}
	commitGB := func() error {
		if g.manager != nil {
			return g.manager.ReplaceBindingsBeforeCommit(bindings, commitMedia)
		}
		var manager *gb28181.Manager
		if cfg.HasGB() {
			var err error
			manager, err = gb28181.NewManager(cfg.SIP, slog.Default())
			if err != nil {
				return fmt.Errorf("create GB28181 manager: %w", err)
			}
		} else {
			manager = gb28181.NewLocalManager(slog.Default())
		}
		if err := commitMedia(); err != nil {
			return errors.Join(err, manager.CloseBeforeRun())
		}
		for _, b := range bindings {
			manager.AddBinding(b)
		}
		g.manager = manager
		return nil
	}
	switch {
	case g.rtsp != nil:
		err = g.rtsp.ReplaceBeforeCommit(routes, commitGB)
	case len(routes) > 0:
		g.rtsp, err = rtspout.StartBeforeCommit(g.ctx, cfg.RTSPListen, routes, commitGB)
	default:
		err = commitGB()
	}
	if err != nil {
		return err
	}
	for _, source := range cfg.Sources {
		in := next[source.ID]
		if recorder := recorderPlans[in]; in.recorder != recorder {
			in.recorder.Close()
			in.recorder = recorder
		}
		in.recordingConfig = source.Recording
		plan := virtualPlans[in]
		recorders := virtualRecorders[in]
		for id, recorder := range in.virtualRecorders {
			if recorders[id] == nil {
				recorder.Close()
			}
		}
		in.virtualMu.Lock()
		previous := in.virtuals
		in.virtuals, in.virtualChannels = plan, source.VirtualChannels
		in.virtualMu.Unlock()
		in.virtualRecorders = recorders
		for id, v := range previous {
			if plan[id] == nil {
				v.close()
			}
		}
	}
	for in, plan := range plans {
		for id, v := range in.variants {
			if plan[id] == nil {
				v.close()
			}
		}
		in.variants = plan
	}
	for _, start := range startPublishers {
		start()
	}
	for output, binding := range rebind {
		output.ReplaceBinding(binding.input, binding.id)
	}
	for _, in := range g.inputs {
		for _, output := range in.srtOutputs {
			if _, kept := rebind[output]; !kept {
				output.Close()
			}
		}
		for _, output := range in.whipOutputs {
			if _, kept := rebind[output]; !kept {
				output.Close()
			}
		}
		// Retired sources must not close a transferred publisher on shutdown.
		in.srtOutputs, in.whipOutputs = nil, nil
	}
	for _, in := range next {
		in.srtOutputs, in.whipOutputs = srtPlans[in], whipPlans[in]
	}
	var retired []*input
	for id, in := range g.inputs {
		if next[id] != in {
			in.cancel()
			retired = append(retired, in)
		}
	}
	for _, in := range retired {
		in.closeSRTOutputs()
		in.closeWHIPOutputs()
		in.closeRecorder()
		in.wait()
	}
	g.level.Set(level)
	g.bindProgramCheckpoints(cfg, next, time.Now())
	g.cfg, g.inputs = cfg, next
	g.appearanceCheckpoints.finishRestore()
	g.captureAppearanceCheckpoints(time.Now(), true)
	g.retainAppearanceBindings()
	g.syncDigitalCruises(time.Now())
	for _, start := range startIntegrations {
		start()
	}
	for _, in := range added {
		if in.cfg.Disabled {
			close(in.done)
		} else if in.composite == nil {
			in.start()
		}
	}
	return nil
}

// Preflight all clients before any of them may dispatch into a gateway.
// Waiting for a started MQTT client here would deadlock a callback on g.mu.
func (g *Gateway) prepareIntegrations(cfg *config.Config) ([]func(), error) {
	var pending []func()
	if len(g.mqttClients) == 0 && cfg.HasMQTT() {
		mqttConfigs := make([]config.MQTTConfig, 0, 1+len(cfg.MQTTClients))
		if cfg.MQTT.Enabled() {
			mqttConfigs = append(mqttConfigs, cfg.MQTT)
		}
		mqttConfigs = append(mqttConfigs, cfg.MQTTClients...)
		for _, mqttConfig := range mqttConfigs {
			if !mqttConfig.Enabled() {
				continue
			}
			start, err := mqttclient.PrepareWithWorkflow(g.ctx, mqttConfig, g.UpdateOverlay, g.TriggerRecording,
				func(source, filterID, action, id, scene, mode string, ttl int) error {
					_, triggerErr := g.DirectScene(DirectorCommand{Source: source, Filter: filterID, Action: action,
						ID: id, Scene: scene, Mode: mode, TTLSeconds: ttl})
					return triggerErr
				}, g.mqttWorkflow.trigger)
			if err != nil {
				return nil, err
			}
			if start != nil {
				pending = append(pending, func() {
					client := start()
					g.mqttClients = append(g.mqttClients, client)
					if g.mqtt == nil {
						g.mqtt = client
					}
				})
			}
		}
	}
	if g.webhook == nil && len(g.webhooks) == 0 && cfg.HasWebhooks() {
		start, err := webhook.PrepareWithSpool(g.ctx, cfg.Webhook, g.webhookRoot, 0)
		if err != nil {
			return nil, err
		}
		if start != nil {
			pending = append(pending, func() { g.webhook = start() })
		}
		for i, receiver := range cfg.Webhooks {
			start, err := webhook.PrepareWithSpool(g.ctx, receiver, g.webhookRoot, i+1)
			if err != nil {
				return nil, err
			}
			// Preserve the configured receiver indexes for disabled slots.
			pending = append(pending, func() {
				var client *webhook.Client
				if start != nil {
					client = start()
				}
				g.webhooks = append(g.webhooks, client)
			})
		}
	}
	return pending, nil
}

// A composite with a deliberately disabled camera must stop as a whole.
// Keeping the saved layout intact allows it to resume with its original masks
// and audio choice when that camera is enabled again.
func disabledInputs(sources []config.Source) map[string]bool {
	disabled := make(map[string]bool)
	for _, s := range sources {
		if s.Disabled {
			disabled[s.ID] = true
		}
	}
	for _, s := range sources {
		if s.Composite != nil && slices.ContainsFunc(s.Composite.Sources, func(id string) bool { return disabled[id] }) {
			disabled[s.ID] = true
		}
	}
	return disabled
}

func pausedTargets(targets []config.Platform, paused bool) []config.Platform {
	if !paused {
		return targets
	}
	targets = slices.Clone(targets)
	for i := range targets {
		targets[i].Disabled = true
	}
	return targets
}

func prepareRecorder(ctx context.Context, fanout *media.Fanout, directory string, spec config.RecordingConfig) (*recording.Reservation, error) {
	return recording.Prepare(ctx, fanout, recording.Config{
		Directory:         directory,
		SegmentDuration:   time.Duration(spec.LoopSegmentSeconds) * time.Second,
		PreEventDuration:  time.Duration(spec.PreEventSeconds) * time.Second,
		EventPostDuration: time.Duration(spec.PostEventSeconds) * time.Second,
		RingBytes:         int64(spec.RingMaxMiB) * 1024 * 1024,
		MaxBytes:          int64(spec.MaxMiB) * 1024 * 1024,
		MaxFiles:          spec.MaxFiles,
		RetainFor:         time.Duration(spec.RetentionHours) * time.Hour,
	})
}

// RequiresRestart is shared by live reload and the editor's preview. Both
// callers compare configurations after filling in defaults.
func RequiresRestart(current, next *config.Config) bool {
	if current.SIP != next.SIP || current.HasGB() != next.HasGB() || current.RTSPListen != next.RTSPListen ||
		current.WorkflowSetFile != next.WorkflowSetFile ||
		!slices.Equal(current.VariableNamespaces, next.VariableNamespaces) ||
		!Lite && current.PersistVariables() != next.PersistVariables() ||
		!config.EqualMQTT(current.MQTT, next.MQTT) || !slices.EqualFunc(current.MQTTClients, next.MQTTClients, config.EqualMQTT) ||
		current.Webhook != next.Webhook || !slices.Equal(current.Webhooks, next.Webhooks) ||
		current.FilterMaxWorkers != next.FilterMaxWorkers ||
		current.FilterCPULimitPercent != next.FilterCPULimitPercent || current.MemoryLimitMiB != next.MemoryLimitMiB || current.MaxProcs != next.MaxProcs {
		return true
	}
	previous := make(map[string]config.Source, len(current.Sources))
	currentDisabled, nextDisabled := disabledInputs(current.Sources), disabledInputs(next.Sources)
	for _, item := range current.Sources {
		item.Disabled = currentDisabled[item.ID]
		previous[item.ID] = item
	}
	for _, item := range next.Sources {
		item.Disabled = nextDisabled[item.ID]
		old, exists := previous[item.ID]
		if !exists {
			continue
		}
		if !old.Disabled && !item.Disabled && old.Recording.Enabled() && item.Recording.Enabled() &&
			(old.Recording != item.Recording || !sameInputSettings(inputSettings(old), inputSettings(item))) {
			return true
		}
		if requiresVirtualRecordingRestart(old, item) {
			return true
		}
	}
	return false
}

func inputSettings(item config.Source) config.Source {
	item.Targets = nil
	item.RTSPOutputs = nil
	item.SRTOutputs = nil
	item.WHIPOutputs = nil
	item.Recording = config.RecordingConfig{}
	item.VirtualChannels = nil
	return item
}

func (g *Gateway) TriggerRecording(sourceID string) error {
	if g == nil {
		return errors.New("event recording is not enabled for this source")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	name, channelID, virtual := strings.Cut(sourceID, "#")
	in := g.inputs[name]
	if in == nil {
		return errors.New("event recording is not enabled for this source")
	}
	recorder := in.recorder
	if virtual {
		recorder = in.virtualRecorders[channelID]
	}
	if recorder == nil {
		return errors.New("event recording is not enabled for this source")
	}
	return recorder.Trigger()
}

func (g *Gateway) RecordingStatus() map[string]RecordingStatus {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var result map[string]RecordingStatus
	add := func(id string, recorder *recording.Recorder, spec config.RecordingConfig) {
		stats := recorder.Stats()
		if result == nil {
			result = make(map[string]RecordingStatus)
		}
		result[id] = RecordingStatus{
			Enabled: true, EventEnabled: spec.PostEventSeconds > 0,
			RingBytes: stats.RingBytes, BytesOnDisk: stats.BytesOnDisk,
			LoopSegments: stats.LoopSegments, EventFiles: stats.EventFiles,
			RingOverflows: stats.RingOverflows, QueueOverflows: stats.QueueOverflows,
			FailedSegments: stats.FailedSegments, FailedEvents: stats.FailedEvents, ErrorCount: stats.ErrorCount,
		}
	}
	for id, in := range g.inputs {
		if in.recorder != nil {
			add(id, in.recorder, in.recordingConfig)
		}
		for _, channel := range in.virtualChannels {
			if recorder := in.virtualRecorders[channel.ID]; recorder != nil {
				add(id+"#"+channel.ID, recorder, channel.Recording)
			}
		}
	}
	return result
}

func (g *Gateway) WebhookStatus() webhook.Snapshot {
	if g == nil {
		return webhook.Snapshot{}
	}
	g.mu.Lock()
	client := g.webhook
	var spec config.WebhookConfig
	if g.cfg != nil {
		spec = g.cfg.Webhook
	}
	g.mu.Unlock()
	result := client.Snapshot()
	result.ID, result.WorkflowEvents = spec.ID, spec.WorkflowEvents
	result.Disabled = spec.Endpoint != "" && spec.Disabled
	return result
}

// Additional receivers keep their configured order. The primary receiver
// remains available through WebhookStatus for existing API clients.
func (g *Gateway) WebhookStatuses() []webhook.Snapshot {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	clients := g.webhooks
	var specs []config.WebhookConfig
	if g.cfg != nil {
		specs = g.cfg.Webhooks
	}
	g.mu.Unlock()
	if len(specs) == 0 {
		return nil
	}
	results := make([]webhook.Snapshot, len(specs))
	for i, spec := range specs {
		if spec.Disabled {
			results[i].Disabled = true
		} else if i < len(clients) {
			results[i] = clients[i].Snapshot()
		}
		results[i].ID, results[i].WorkflowEvents = spec.ID, spec.WorkflowEvents
	}
	return results
}

func (g *Gateway) WebhookEnabled() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cfg != nil && g.cfg.HasWebhooks()
}

func (g *Gateway) FilterLimitStatus() filter.LimitSnapshot {
	if g == nil || g.filterLimiter == nil {
		return filter.LimitSnapshot{}
	}
	return g.filterLimiter.Snapshot()
}

func Run(ctx context.Context, cfg *config.Config, version string) error {
	return RunWithOptions(ctx, cfg, version, Options{})
}

func RunWithOptions(ctx context.Context, cfg *config.Config, version string, options Options) error {
	if len(cfg.VariableNamespaces) != 0 && options.Serve == nil {
		return errors.New("variable_namespaces requires the Standard gateway with --web")
	}
	if cfg.VariablePersistence != nil && *cfg.VariablePersistence && options.Serve == nil {
		return errors.New("variable_persistence requires the Standard gateway with --web")
	}
	if cfg.HasWorkflowDeployment() && options.Serve == nil {
		return errors.New("workflow deployment requires the Standard gateway with --web")
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	level := new(slog.LevelVar)
	logger, closeLog, logErr := options.openLogger(level, os.Stderr)
	if logErr != nil {
		return logErr
	}
	defer closeLog()
	slog.SetDefault(logger)
	g := &Gateway{ctx: run, level: level, validateWorkflowDeployment: options.ValidateWorkflowDeployment}
	g.appearanceCheckpoints.init(cfg, options.ConfigFile)
	defer g.appearanceCheckpoints.close()
	g.enhancementBaseline.init()
	defer g.enhancementBaseline.close()
	if options.WebhookSpool != "" && cfg.HasWebhooks() {
		root, lock, err := openWebhookSpool(options.WebhookSpool)
		if err != nil {
			return err
		}
		defer root.Close()
		defer lock.Close()
		g.webhookRoot = root
	}
	if cfg.HasMQTTWorkflows() {
		if options.Serve == nil {
			return errors.New("MQTT workflow routes require the Standard gateway with --web")
		}
		g.mqttWorkflow = &mqttWorkflowInput{ready: make(chan struct{})}
	}
	applyProcessLimits(cfg)
	if err := g.configure(cfg); err != nil {
		return err
	}
	logger.Info("starting gateway", "version", version)
	if !Lite && cfg.FilterCPULimitPercent > 0 {
		var cpuWatch sync.WaitGroup
		cpuWatch.Go(func() { g.filterLimiter.WatchCPU(run, cfg.FilterCPULimitPercent) })
		defer cpuWatch.Wait() // runManager cancels run before returning
	}
	if options.Serve == nil && options.DiagnosticsFile == "" && options.WatchPath == "" && !cfg.HasWebhooks() && !g.hasSceneTriggers() && !g.appearanceCheckpoints.enabled() {
		return g.runManager(cancel)
	}
	var wg sync.WaitGroup
	var auxErr error
	wg.Go(func() {
		select {
		case <-run.Done():
			return
		case <-g.manager.Started():
		}
		auxErr = g.serve(options)
		cancel()
	})
	err := g.runManager(cancel)
	wg.Wait()
	if options.DiagnosticsFile != "" && g.Monitor != nil && auxErr == nil {
		// All media workers have returned. Capture late closes without
		// notifying the stopped webhook or racing the periodic file writer.
		g.Monitor.Record(time.Now(), g.monitorSnapshot())
		auxErr = g.Monitor.WriteHistory(options.DiagnosticsFile)
	}
	return errors.Join(err, auxErr)
}

func (g *Gateway) runManager(cancel context.CancelFunc) error {
	err := g.manager.Run(g.ctx)
	cancel()
	// An in-flight MQTT command may need g.mu to finish. Drain it before
	// locking the gateway to retire the recording and overlay workers.
	for _, client := range g.mqttClients {
		client.Close()
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.captureAppearanceCheckpoints(time.Now(), true)
	if g.rtsp != nil {
		g.rtsp.Close()
	}
	g.webhook.Close()
	for _, client := range g.webhooks {
		client.Close()
	}
	for _, in := range g.inputs {
		in.closeSRTOutputs()
		in.closeWHIPOutputs()
		in.closeRecorder()
	}
	for _, in := range g.inputs {
		in.wait()
	}
	g.captureProgramCheckpoints()
	if err != nil {
		return fmt.Errorf("GB28181 manager exited: %w", err)
	}
	return nil
}
