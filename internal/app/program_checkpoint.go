//go:build !lite && !liteweb

package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"maps"
	"sync/atomic"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
	"streambridge/internal/virtualsource"
)

type programCheckpointStore struct {
	active     atomic.Bool
	state      atomic.Uint32
	readFailed bool
	lastSaved  map[string]virtualsource.Progress
	pending    map[string]virtualsource.Progress
}

type programCheckpointBinding struct {
	key      string
	store    *programCheckpointStore
	restored bool
}

func (p *programCheckpointStore) setUnavailable() {
	if p.state.Swap(checkpointUnavailable) != checkpointUnavailable {
		slog.Warn("program progress unavailable; check the private state files beside the gateway configuration")
	}
}

func (b *programCheckpointBinding) describe(program *status.VirtualProgram) {
	if b != nil && program != nil {
		program.ProgressCheckpoint = checkpointStatus(b.store.state.Load())
		program.ProgressRestored = b.restored
	}
}

// A checkpoint only names the hash of a complete, normalized program. Never
// write file names, variable bindings or any media to the checkpoint.
func programCheckpointKey(id string, spec config.VirtualSource) string {
	program := spec.WithDefaults()
	program.PersistProgress = false
	raw, err := json.Marshal(struct {
		Channel string
		Program config.VirtualSource
	}{id, program})
	if err != nil {
		return ""
	}
	key := sha256.Sum256(append([]byte("streambridge/program-progress/v1\x00"), raw...))
	return hex.EncodeToString(key[:])
}

// Called after the old inputs have stopped, before starting replacements.
// Reload must use the last published picture, even if the disk writer has
// not completed a periodic checkpoint. A failed reload never reaches here.
func (g *Gateway) bindProgramCheckpoints(cfg *config.Config, next map[string]*input, now time.Time) {
	p := &g.appearanceCheckpoints.programs
	active := false
	for _, source := range cfg.Sources {
		in := next[source.ID]
		if in == nil || in.virtual == nil {
			continue
		}
		var binding *programCheckpointBinding
		old := g.inputs[source.ID]
		if source.VirtualSource.PersistProgress {
			active = true
			key := programCheckpointKey(source.ID, *source.VirtualSource)
			binding = &programCheckpointBinding{key: key, store: p}
			var point virtualsource.Progress
			if key == "" {
				p.setUnavailable()
			} else if g.cfg == nil {
				point = p.lastSaved[key]
			} else if old != nil && old.programCheckpoint != nil && old.programCheckpoint.key == key {
				if old == in {
					continue
				}
				point = old.virtual.Progress()
			}
			if point != (virtualsource.Progress{}) {
				binding.restored = in.virtual.RestoreProgress(point, now)
				if !binding.restored {
					p.readFailed = true
					p.setUnavailable()
				}
			}
		}
		in.virtualMu.Lock()
		in.programCheckpoint = binding
		in.virtualMu.Unlock()
	}
	p.active.Store(active)
}

func (g *Gateway) captureProgramCheckpoints() {
	s := &g.appearanceCheckpoints
	p := &s.programs
	if !p.active.Load() && len(p.lastSaved) == 0 {
		return
	}
	if s.path == "" || p.readFailed {
		p.setUnavailable()
		return
	}
	// Most captures have no changes (idle, paused or advancing by origin).
	// Clone only on the first change so an in-flight writer sees a stable map.
	entries := p.lastSaved
	var changed bool
	count := 0
	for _, in := range g.inputs {
		b := in.programCheckpoint
		if b == nil {
			continue
		}
		point := in.virtual.Progress()
		if point == (virtualsource.Progress{}) {
			continue
		}
		count++
		if b.key == "" || !point.Valid(time.Now()) || count > config.MaxPersistedPrograms {
			p.setUnavailable()
			return
		}
		if entries[b.key] != point {
			if !changed {
				entries = maps.Clone(p.lastSaved)
				if entries == nil {
					entries = make(map[string]virtualsource.Progress)
				}
				changed = true
			}
			entries[b.key] = point
		}
	}
	if count != len(entries) {
		// An opt-out, deletion or changed playlist must also erase the old key.
		retained := make(map[string]virtualsource.Progress, count)
		for _, in := range g.inputs {
			if b := in.programCheckpoint; b != nil {
				if point, ok := entries[b.key]; ok {
					retained[b.key] = point
				}
			}
		}
		entries, changed = retained, true
	}
	if !changed && p.state.Load() == checkpointReady {
		return
	}
	if entries == nil {
		entries = make(map[string]virtualsource.Progress)
	}
	p.lastSaved = entries
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		p.pending = entries
		s.startWriter()
	}
}
