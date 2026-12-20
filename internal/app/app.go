package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/control/onvif"
	"streambridge/internal/gb28181"
	"streambridge/internal/media"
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

func Run(ctx context.Context, cfg *config.Config, version string) error {
	return RunWithStatus(ctx, cfg, version, nil)
}

func RunWithStatus(ctx context.Context, cfg *config.Config, version string, serve func(context.Context, func() status.Snapshot) error) error {
	level := new(slog.LevelVar)
	if err := level.UnmarshalText([]byte(cfg.LogLevel)); err != nil {
		return fmt.Errorf("configure log level: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level, ReplaceAttr: redactLogAttr}))
	slog.SetDefault(logger)
	logger.Info("starting gateway", "version", version)

	controllers := make(map[string]*onvif.Controller)
	for _, sourceConfig := range cfg.Sources {
		if sourceConfig.ONVIF.Endpoint == "" {
			continue
		}
		controller, err := onvif.New(sourceConfig.ONVIF)
		if err != nil {
			for _, opened := range controllers {
				_ = opened.Close()
			}
			return fmt.Errorf("create ONVIF controller for source %q: %w", sourceConfig.ID, err)
		}
		controllers[sourceConfig.ID] = controller
	}

	manager, err := gb28181.NewManager(cfg.SIP, logger)
	if err != nil {
		for _, controller := range controllers {
			_ = controller.Close()
		}
		return fmt.Errorf("create GB28181 manager: %w", err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var sourceWG sync.WaitGroup
	for _, sourceConfig := range cfg.Sources {
		fanout := media.NewLimitedFanout(media.Limits{
			QueueSize: sourceConfig.QueueSize, QueueBytes: sourceConfig.QueueMaxKiB * 1024,
			MaxAge: time.Duration(sourceConfig.QueueMaxMS) * time.Millisecond, MaxSessions: sourceConfig.MaxSessions,
		})
		for _, target := range sourceConfig.Targets {
			manager.AddTarget(sourceConfig.ID, target, fanout)
		}
		if controller := controllers[sourceConfig.ID]; controller != nil {
			manager.AddControl(sourceConfig.ID, controller)
		}
		rtspSource := &source.RTSPSource{
			ID: sourceConfig.ID, URL: sourceConfig.URL,
			MinDelay: sourceConfig.Reconnect.MinDelay, MaxDelay: sourceConfig.Reconnect.MaxDelay,
			Fanout: fanout, Transport: sourceConfig.RTSPTransport, Logger: logger,
			OnDemand: sourceConfig.OnDemand, IdleTimeout: time.Duration(sourceConfig.IdleTimeoutSecs) * time.Second,
			ReadTimeout:   time.Duration(sourceConfig.ReadTimeoutSecs) * time.Second,
			PSMuxRateKbps: sourceConfig.PSMuxRateKbps,
		}
		manager.AddSourceStatus(sourceConfig.ID, rtspSource.Snapshot)
		sourceWG.Add(1)
		go func(rtspSource *source.RTSPSource) {
			defer sourceWG.Done()
			if err := rtspSource.Run(runCtx); err != nil && runCtx.Err() == nil {
				logger.Error("RTSP source exited", "source", rtspSource.ID, "error", err)
			}
		}(rtspSource)
	}
	managerErr := make(chan error, 1)
	go func() { managerErr <- manager.Run(runCtx) }()
	var webErr error
	if serve != nil {
		sourceWG.Go(func() {
			webErr = serve(runCtx, manager.Snapshot)
			cancel()
		})
	}
	err = <-managerErr
	cancel()
	sourceWG.Wait()
	if err != nil {
		return fmt.Errorf("GB28181 manager exited: %w", err)
	}
	return webErr
}
