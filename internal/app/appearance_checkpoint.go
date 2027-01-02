//go:build !lite && !liteweb

package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/config"
)

const (
	appearanceCheckpointPeriod = 30 * time.Second
	appearanceCheckpointLimit  = 6 << 20
	appearanceCheckpointCount  = 4096
)

const (
	checkpointPending uint32 = iota
	checkpointReady
	checkpointUnavailable
)

type appearanceCheckpoint struct {
	Elapsed time.Duration                `json:"elapsed_ns"`
	Runs    int                          `json:"runs"`
	Skipped int                          `json:"skipped"`
	History *appearanceHistoryCheckpoint `json:"history,omitempty"`
}

type appearanceCheckpointBinding struct {
	key     string
	storage *appearanceCheckpointStore
}

// Startup loads once, before any viewer can connect. Runtime collections
// belong to Gateway.mu, while a single on-demand writer owns the disk.
type appearanceCheckpointStore struct {
	path        string
	restored    map[string]appearanceCheckpoint
	lastSaved   map[string]appearanceCheckpoint
	lastCapture time.Time
	flushSoon   bool
	readFailed  bool
	active      atomic.Bool
	state       atomic.Uint32
	programs    programCheckpointStore

	mu      sync.Mutex
	pending map[string]appearanceCheckpoint
	done    chan struct{}
	closed  bool
	disk    *appearanceCheckpointDisk
}

func (s *appearanceCheckpointStore) init(cfg *config.Config, path string) {
	if path != "" {
		s.path, _ = filepath.Abs(path)
	}
	wanted := false
	for _, filter := range cfg.Filters {
		for _, rule := range filter.AppearanceByID() {
			if needsAppearanceCheckpoint(rule) {
				wanted = true
				break
			}
		}
		if wanted {
			break
		}
	}
	programsWanted := slices.ContainsFunc(cfg.Sources, func(source config.Source) bool {
		return source.VirtualSource != nil && source.VirtualSource.PersistProgress
	})
	if !wanted && !programsWanted {
		if s.path == "" {
			return
		}
		paths := config.AppearanceCheckpointPaths(s.path)
		_, appearanceErr := os.Lstat(paths[0])
		_, programErr := os.Lstat(paths[3])
		if os.IsNotExist(appearanceErr) && os.IsNotExist(programErr) {
			return
		}
	}
	s.disk, s.restored, s.programs.lastSaved = openAppearanceCheckpointDisk(s.path)
	if s.disk == nil || !s.disk.appearanceOK {
		s.readFailed = true
		if wanted || s.disk != nil {
			s.setUnavailable()
		}
	} else {
		s.lastSaved = s.restored
		s.state.Store(checkpointReady)
	}
	if s.disk == nil || !s.disk.programsOK {
		s.programs.readFailed = true
		if programsWanted || s.disk != nil {
			s.programs.setUnavailable()
		}
	} else {
		s.programs.state.Store(checkpointReady)
	}
}

func (s *appearanceCheckpointStore) enabled() bool {
	return s.active.Load() || s.programs.active.Load()
}

func (s *appearanceCheckpointStore) finishRestore() {
	s.restored = nil
}

func (g *Gateway) stageAppearanceCheckpoints() {
	s := &g.appearanceCheckpoints
	if g.cfg != nil && s.active.Load() {
		entries, _ := g.appearanceCheckpointEntries(time.Now())
		if len(entries) <= appearanceCheckpointCount {
			s.restored = entries
		}
	}
}

func (s *appearanceCheckpointStore) setUnavailable() {
	if s.state.Swap(checkpointUnavailable) != checkpointUnavailable {
		slog.Warn("appearance checkpoint unavailable; check the private state files beside the gateway configuration")
	}
}

func (s *appearanceCheckpointStore) status() string {
	return checkpointStatus(s.state.Load())
}

func checkpointStatus(state uint32) string {
	switch state {
	case checkpointReady:
		return "ready"
	case checkpointUnavailable:
		return "unavailable"
	default:
		return "pending"
	}
}

func newAppearanceCheckpointBinding(s *appearanceCheckpointStore, scope appearanceCheckpointScope, rule *config.AppearanceRule) *appearanceCheckpointBinding {
	// Only the opaque digest of this definition is stored. A new rule,
	// template or channel cannot resume an old occurrence.
	// The opt-in retention flag is independent of the timeline. Keep the
	// original v1 digest when an operator enables or disables it.
	definition := *rule
	definition.PersistHistory = false
	data, err := json.Marshal(struct {
		Scope appearanceCheckpointScope
		Rule  *config.AppearanceRule
	}{scope, &definition})
	if err != nil {
		return nil
	}
	key := sha256.Sum256(data)
	return &appearanceCheckpointBinding{hex.EncodeToString(key[:]), s}
}

func (s *appearanceState) restoreAppearanceCheckpoint() {
	if s.checkpoint == nil {
		return
	}
	saved, ok := s.checkpoint.storage.restored[s.checkpoint.key]
	if !ok {
		return
	}
	if s.plan.Rule.PersistHistory && saved.History != nil {
		s.savedHistory = saved.History
		copy(s.days[:], saved.History.Days)
		s.recentEvents = slices.Clone(saved.History.Events)
	}
	live := s.plan.LiveDuration
	if live == nil || live.Restart != "resume" || saved.Runs == 0 && saved.Skipped == 0 && saved.Elapsed == 0 {
		return
	}
	used := saved.Runs + saved.Skipped
	if live.Repeat == "once" && used > 1 || live.MaxRuns > 0 && used > live.MaxRuns {
		return
	}
	threshold := time.Duration(live.ThresholdSeconds(used)) * time.Second
	s.live = &appearanceLiveClock{runs: saved.Runs, skipped: saved.Skipped, frozen: min(saved.Elapsed, threshold), awaitFrame: true}
}

// This is called with Gateway.mu after commit and at shutdown, or from the
// existing status sampler. Disk waits are independent of the media graph.
func (g *Gateway) captureAppearanceCheckpoints(now time.Time, force bool) {
	s := &g.appearanceCheckpoints
	if !force && (!s.enabled() || !s.flushSoon && now.Sub(s.lastCapture) < appearanceCheckpointPeriod) {
		return
	}
	s.lastCapture = now
	s.flushSoon = false
	g.captureProgramCheckpoints()
	if !force && !s.active.Load() {
		return
	}
	entries, active := g.appearanceCheckpointEntries(now)
	wasActive := s.active.Swap(active)
	if !active && !wasActive && s.lastSaved == nil {
		return
	}
	if len(entries) > appearanceCheckpointCount {
		s.setUnavailable()
		return
	}
	if s.path == "" || s.readFailed {
		s.setUnavailable()
		return
	}
	if s.state.Load() == checkpointReady && maps.Equal(entries, s.lastSaved) {
		return
	}
	if entries == nil {
		entries = make(map[string]appearanceCheckpoint)
	}
	// Publish an immutable collection. If storage is slow, the newest
	// collection replaces the queued one without waiting on fsync.
	s.lastSaved = entries
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.pending = entries
	s.startWriter()
}

// Both files share one process lock and a coalescing writer. The caller
// owns s.mu and has checked that shutdown has not closed the store.
func (s *appearanceCheckpointStore) startWriter() {
	if s.done == nil {
		s.done = make(chan struct{})
		go s.write()
	}
}

func (g *Gateway) appearanceCheckpointEntries(now time.Time) (map[string]appearanceCheckpoint, bool) {
	var entries map[string]appearanceCheckpoint
	active := false
	collect := func(v *variant) {
		samples := make(deliverySamples)
		for _, rule := range v.appearances {
			if rule.checkpoint == nil {
				continue
			}
			active = true
			if len(entries) > appearanceCheckpointCount {
				return
			}
			point := appearanceCheckpoint{History: rule.captureHistory(now)}
			if rule.live != nil && rule.plan.LiveDuration.Restart == "resume" {
				progress := samples.get(rule.live.clock, false)
				threshold := rule.plan.LiveDuration.ThresholdSeconds(rule.liveSlots())
				point.Elapsed = min(rule.elapsedLive(progress), time.Duration(threshold)*time.Second)
				point.Runs, point.Skipped = rule.live.runs, rule.live.skipped
			}
			if point != (appearanceCheckpoint{}) {
				if entries == nil {
					entries = make(map[string]appearanceCheckpoint)
				}
				entries[rule.checkpoint.key] = point
			}
		}
	}
	for _, in := range g.inputs {
		for _, v := range in.variants {
			collect(v)
		}
		for _, v := range in.virtuals {
			collect(v)
		}
	}
	return entries, active
}

func (s *appearanceCheckpointStore) write() {
	if s.disk == nil {
		s.disk, _, _ = openAppearanceCheckpointDisk(s.path)
	}
	s.mu.Lock()
	for s.pending != nil || s.programs.pending != nil {
		entries, programs := s.pending, s.programs.pending
		s.pending, s.programs.pending = nil, nil
		s.mu.Unlock()
		if entries != nil {
			if s.disk != nil && s.disk.appearanceOK && writeCheckpoint(s.disk.root, s.disk.appearance, entries) {
				s.state.Store(checkpointReady)
			} else {
				s.setUnavailable()
			}
		}
		if programs != nil {
			if s.disk != nil && s.disk.programsOK && writeCheckpoint(s.disk.root, s.disk.programs, programs) {
				s.programs.state.Store(checkpointReady)
			} else {
				s.programs.setUnavailable()
			}
		}
		s.mu.Lock()
	}
	if s.closed {
		s.disk.close()
		s.disk = nil
	}
	close(s.done)
	s.done = nil
	s.mu.Unlock()
}

func (s *appearanceCheckpointStore) close() {
	s.mu.Lock()
	s.closed = true
	done := s.done
	if done == nil {
		s.disk.close()
		s.disk = nil
	}
	s.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			slog.Warn("gateway checkpoint is still pending at shutdown")
		}
	}
}

func (p appearanceCheckpoint) valid() bool {
	return p.Elapsed >= 0 && p.Elapsed <= config.AppearanceLiveMaxSeconds*time.Second &&
		p.Runs >= 0 && p.Skipped >= 0 && p.Runs <= math.MaxInt32-p.Skipped && p.History.valid()
}
