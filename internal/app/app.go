package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/control"
	"streambridge/internal/gb28181"
	"streambridge/internal/media"
	"streambridge/internal/mqttclient"
	"streambridge/internal/rtspout"
	"streambridge/internal/secrets"
	"streambridge/internal/source"
	"streambridge/internal/status"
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
	Serve           func(context.Context, *Gateway) error
	WatchPath       string
	DiagnosticsFile string
	StallSeconds    int64
}

type Gateway struct {
	mu           sync.Mutex
	lastRevision [sha256.Size]byte
	ctx          context.Context
	manager      *gb28181.Manager
	level        *slog.LevelVar
	cfg          *config.Config
	inputs       map[string]*input
	rtsp         *rtspout.Server
	mqtt         *mqttclient.Client
	Monitor      *status.Monitor
}

type input struct {
	cfg      config.Source
	source   *source.RTSPSource
	control  control.PTZ
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	variants map[string]*variant
}

func prepareInput(ctx context.Context, c config.Source) (*input, error) {
	var controller control.PTZ
	if c.ONVIF.Endpoint != "" {
		var err error
		controller, err = newController(c.ONVIF)
		if err != nil {
			return nil, fmt.Errorf("create ONVIF controller for source %q: %w", c.ID, err)
		}
	}
	fanout := newFanout(c)
	rtsp := &source.RTSPSource{
		Generation: status.NewGeneration(), ID: c.ID, URL: c.URL, BackupURL: c.BackupURL, Fanout: fanout, Logger: slog.Default(),
		MinDelay: c.Reconnect.MinDelay, MaxDelay: c.Reconnect.MaxDelay, Transport: c.RTSPTransport,
		OnDemand: c.OnDemand, IdleTimeout: time.Duration(c.IdleTimeoutSecs) * time.Second,
		ReadTimeout: time.Duration(c.ReadTimeoutSecs) * time.Second, PSMuxRateKbps: c.PSMuxRateKbps,
		KeyframeRequest: c.KeyframeRequest,
	}
	run, cancel := context.WithCancel(ctx)
	return &input{cfg: c, control: controller, source: rtsp, ctx: run, cancel: cancel, done: make(chan struct{}), variants: make(map[string]*variant)}, nil
}

func (i *input) start() {
	go func() {
		defer close(i.done)
		if err := i.source.Run(i.ctx); err != nil && i.ctx.Err() == nil {
			slog.Error("RTSP source exited", "source", i.source.ID, "error", err)
		}
	}()
}

func (i *input) closeControl() {
	if i.control != nil {
		if err := i.control.Close(); err != nil {
			slog.Error("close retired camera controller", "source", i.cfg.ID, "error", err)
		}
	}
}

func (g *Gateway) Preview(id string) (media.Subscriber, bool) {
	return g.subscribe(id, false)
}

func (g *Gateway) Units(id string) (media.Subscriber, bool) {
	return g.subscribe(id, true)
}

func (g *Gateway) subscribe(id string, units bool) (media.Subscriber, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	name, filterID, filtered := strings.Cut(id, "/")
	in := g.inputs[name]
	if in == nil || in.ctx.Err() != nil {
		return media.Subscriber{}, false
	}
	fanout, ctx := in.source.Fanout, in.ctx
	if filtered {
		v := in.variants[filterID]
		if v == nil {
			for _, spec := range g.cfg.Filters {
				if spec.ID == filterID {
					v = newVariant(in)
					in.variants[filterID] = v
					v.apply(spec, in.source.Fanout)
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
	if ok {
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
	if cfg.SIP != g.cfg.SIP || cfg.HasGB() != g.cfg.HasGB() || cfg.RTSPListen != g.cfg.RTSPListen || cfg.MQTT != g.cfg.MQTT {
		return ErrRestart
	}
	if reflect.DeepEqual(cfg, g.cfg) {
		return nil
	}
	return g.configure(cfg)
}

// Stage all inputs before touching live SIP routes. Removing targets from the
// input comparison keeps the camera, its muxer and existing fanout intact.
func (g *Gateway) configure(cfg *config.Config) (err error) {
	if err := g.ctx.Err(); err != nil {
		return err
	}
	if err := CheckFeatures(cfg); err != nil {
		return err
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		return fmt.Errorf("configure log level: %w", err)
	}
	next := make(map[string]*input, len(cfg.Sources))
	var bindings []gb28181.Binding
	var routes []rtspout.Route
	plans := make(map[*input]map[string]*variant)
	specs := make(map[string]config.Filter, len(cfg.Filters))
	for _, spec := range cfg.Filters {
		specs[spec.ID] = spec
	}
	var added []*input
	defer func() {
		if err != nil {
			for in, plan := range plans {
				for id, v := range plan {
					if v != in.variants[id] {
						v.close()
					}
				}
			}
			for _, in := range added {
				in.cancel()
				in.closeControl()
			}
		}
	}()
	for _, c := range cfg.Sources {
		targets := c.Targets
		outputs := c.RTSPOutputs
		c.RTSPOutputs = nil
		c.Targets = nil
		in := g.inputs[c.ID]
		if in == nil || !reflect.DeepEqual(c, in.cfg) {
			in, err = prepareInput(g.ctx, c)
			if err != nil {
				return err
			}
			added = append(added, in)
		}
		next[c.ID] = in
		plan := make(map[string]*variant)
		plans[in] = plan
		for id, v := range in.variants {
			if _, ok := specs[id]; ok {
				plan[id] = v
			}
		}
		b := gb28181.Binding{ID: c.ID, Fanout: in.source.Fanout, Control: in.control, Snapshot: in.source.Snapshot, Targets: targets, Outputs: make(map[string]*media.Fanout)}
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
		for _, t := range targets {
			assign(t.Filter)
		}
		for _, o := range outputs {
			routes = append(routes, rtspout.Route{Config: o, Input: assign(o.Filter)})
		}
		bindings = append(bindings, b)
	}
	if g.manager == nil {
		if len(routes) > 0 {
			g.rtsp, err = rtspout.Start(g.ctx, cfg.RTSPListen, routes)
			if err != nil {
				return err
			}
		}
		if cfg.HasGB() {
			g.manager, err = gb28181.NewManager(cfg.SIP, slog.Default())
			if err != nil {
				if g.rtsp != nil {
					g.rtsp.Close()
				}
				return fmt.Errorf("create GB28181 manager: %w", err)
			}
		} else {
			g.manager = gb28181.NewLocalManager(slog.Default())
		}
		for _, b := range bindings {
			for _, target := range b.Targets {
				g.manager.AddTarget(b.ID, target, b.Output(target.Filter))
			}
			if b.Control != nil {
				g.manager.AddControl(b.ID, b.Control)
			}
			g.manager.AddSourceStatus(b.ID, b.Snapshot)
		}
	} else {
		var stagedRTSP *rtspout.Server
		if g.rtsp == nil && len(routes) > 0 {
			stagedRTSP, err = rtspout.Start(g.ctx, cfg.RTSPListen, routes)
			if err != nil {
				return err
			}
		}
		if err = g.manager.ReplaceBindings(bindings); err != nil {
			if stagedRTSP != nil {
				stagedRTSP.Close()
			}
			return err
		}
		if stagedRTSP != nil {
			g.rtsp = stagedRTSP
		} else if g.rtsp != nil {
			err = g.rtsp.Replace(routes)
			if err != nil {
				return err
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
		for id, v := range plan {
			v.apply(specs[id], in.source.Fanout)
		}
	}
	var retired []*input
	for id, in := range g.inputs {
		if next[id] != in {
			in.cancel()
			retired = append(retired, in)
		}
	}
	for _, in := range retired {
		in.wait()
	}
	g.level.Set(level)
	g.cfg, g.inputs = cfg, next
	if g.mqtt == nil && cfg.MQTT.Broker != "" {
		client, startErr := mqttclient.Start(g.ctx, cfg.MQTT, g.UpdateOverlay)
		if startErr != nil {
			return startErr
		}
		g.mqtt = client
	}
	for _, in := range added {
		in.start()
	}
	return nil
}

func Run(ctx context.Context, cfg *config.Config, version string) error {
	return RunWithOptions(ctx, cfg, version, Options{})
}

func RunWithOptions(ctx context.Context, cfg *config.Config, version string, options Options) error {
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	level := new(slog.LevelVar)
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level, ReplaceAttr: redactLogAttr}))
	slog.SetDefault(logger)
	g := &Gateway{ctx: run, level: level}
	if err := g.configure(cfg); err != nil {
		return err
	}
	logger.Info("starting gateway", "version", version)
	if options.Serve == nil && options.DiagnosticsFile == "" && options.WatchPath == "" {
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
	return errors.Join(err, auxErr)
}

func (g *Gateway) runManager(cancel context.CancelFunc) error {
	err := g.manager.Run(g.ctx)
	cancel()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.rtsp != nil {
		g.rtsp.Close()
	}
	if g.mqtt != nil {
		g.mqtt.Close()
	}
	for _, in := range g.inputs {
		in.wait()
	}
	if err != nil {
		return fmt.Errorf("GB28181 manager exited: %w", err)
	}
	return nil
}
