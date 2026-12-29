package app

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"time"

	"streambridge/internal/status"
)

func (g *Gateway) serve(options Options) error {
	ctx, cancel := context.WithCancel(g.ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	if options.DiagnosticsFile != "" || options.Serve != nil || options.WatchPath != "" || g.cfg.HasWebhooks() || g.hasSceneTriggers() {
		now := time.Now()
		g.Monitor = status.NewMonitor(now, options.StallSeconds, slog.Default())
		g.sample()
		if options.DiagnosticsFile != "" {
			if err := g.Monitor.WriteHistory(options.DiagnosticsFile); err != nil {
				return err
			}
		}
		wg.Go(func() { g.monitor(ctx, options.DiagnosticsFile) })
	}
	if options.WatchPath != "" {
		if options.Serve != nil && !Lite {
			g.watchUpdates = make(chan struct{}, 1)
		}
		wg.Go(func() { g.watch(ctx, options.WatchPath) })
	}
	if options.Serve != nil {
		return options.Serve(ctx, g)
	}
	<-ctx.Done()
	return nil
}

// Build the complete sample before publication. Callers hold g.mu or have
// already joined the manager and its configuration watchers.
func (g *Gateway) monitorSnapshot() status.Snapshot {
	snapshot := g.manager.Snapshot()
	for i := range snapshot.Sources {
		source := &snapshot.Sources[i]
		in := g.inputs[source.ID]
		if in == nil {
			continue
		}
		for j := range source.Targets {
			target := &source.Targets[j]
			if v := in.variants[target.Filter]; v != nil {
				target.FilterFPS = v.spec.FPS
			}
		}
	}
	return snapshot
}

func (g *Gateway) sample() {
	g.mu.Lock()
	defer g.mu.Unlock()
	snapshot := g.monitorSnapshot()
	now := time.Now()
	g.Monitor.Record(now, snapshot)
	snapshot = g.Monitor.Current()
	if g.webhook != nil || len(g.webhooks) != 0 {
		current := make(map[status.Alert]struct{}, len(snapshot.Alerts))
		for _, alert := range snapshot.Alerts {
			current[alert] = struct{}{}
			if _, active := g.lastAlerts[alert]; !active {
				g.webhook.Notify(alert)
				for _, client := range g.webhooks {
					client.Notify(alert)
				}
			}
		}
		g.lastAlerts = current
	}
	g.syncAlertScenes(snapshot.Alerts, now)
	g.syncScheduledScenes(now)
}

func (g *Gateway) monitor(ctx context.Context, path string) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lastWrite := time.Now()
	for {
		select {
		case <-ticker.C:
			g.sample()
		case <-ctx.Done():
			return // final export follows manager and monitor shutdown
		}
		if path != "" && time.Since(lastWrite) >= 10*time.Second {
			if err := g.Monitor.WriteHistory(path); err != nil {
				slog.Error("write diagnostics", "error", err)
			}
			lastWrite = time.Now()
		}
	}
}

// WatchUpdates is the editor's coalesced signal to re-read the current
// configuration. It is nil when no file watcher is running. Direct editor
// changes already synchronize their bindings before replying to the caller.
func (g *Gateway) WatchUpdates() <-chan struct{} {
	if g == nil {
		return nil
	}
	return g.watchUpdates
}

func (g *Gateway) watch(ctx context.Context, path string) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var unreadable bool
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		// Read while holding the reload lock so a stale poll cannot undo a
		// newer application initiated from the editor.
		g.mu.Lock()
		raw, err := os.ReadFile(path)
		if err != nil {
			g.mu.Unlock()
			if !unreadable {
				slog.Error("cannot read watched configuration", "error", err)
			}
			unreadable = true
			continue
		}
		unreadable = false
		previous := g.cfg
		err = g.reload(raw, true)
		changed := g.cfg != previous
		g.mu.Unlock()
		if err != nil {
			slog.Error("configuration reload rejected", "error", err)
		} else if changed {
			select {
			case g.watchUpdates <- struct{}{}:
			default:
			}
		}
	}
}
