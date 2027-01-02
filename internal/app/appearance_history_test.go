//go:build !lite && !liteweb

package app

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/config"
)

func TestAppearanceHistoryCheckpointRestoresBoundedHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	rule := config.AppearanceRule{ID: "shift-notice", Mode: "event", Event: "local-test-event", PersistHistory: true,
		DurationSeconds: 2, Calendar: &config.Schedule{TimeZone: "Asia/Shanghai", Start: "00:00", End: "23:59",
			Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}}}
	spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "clock", Appearance: &rule}}}
	start := func(t *testing.T, spec config.Filter) liveAppearanceFixture {
		t.Helper()
		g, in := detectionGateway(t)
		g.mu.Lock()
		defer g.mu.Unlock()
		g.appearanceCheckpoints.init(&config.Config{Filters: []config.Filter{spec}}, path)
		v := newVariant(in)
		in.variants[spec.ID] = v
		if err := v.apply(g, in, spec); err != nil {
			t.Fatal(err)
		}
		g.appearanceCheckpoints.finishRestore()
		return liveAppearanceFixture{t, g, in, v, spec}
	}
	var saved []AppearanceHistoryEvent
	var recent time.Time
	synctest.Test(t, func(t *testing.T) {
		fixture := start(t, spec)
		// synctest starts at midnight UTC. Use the real scheduler with a
		// fake clock, including a roll from Shanghai's local first day.
		first := time.Now()
		command := AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule.ID, Action: "trigger", Event: rule.Event}
		if _, err := fixture.app.Appearance(command); err != nil {
			t.Fatal(err)
		}
		time.Sleep(16 * time.Hour)
		for range 8 {
			if _, err := fixture.app.Appearance(command); err != nil {
				t.Fatal(err)
			}
			time.Sleep(3 * time.Second)
		}
		fixture.app.mu.Lock()
		state := fixture.variant.appearances[rule.ID]
		current := state.status(time.Now(), "")
		countBefore := state.status(first, "").TodayRuns
		fixture.app.mu.Unlock()
		if current.TodayRuns != 8 || countBefore != 1 || len(current.History.Events) != appearanceEventLimit {
			t.Fatalf("bounded history or day rollover: %+v, previous count %d", current, countBefore)
		}
		saved, recent = current.History.Events, time.Now()
		fixture.saveCheckpoint()
	})
	raw, err := os.ReadFile(config.AppearanceCheckpointPaths(path)[0])
	if err != nil || !bytes.Contains(raw, []byte(`"history"`)) || bytes.Contains(raw, []byte(rule.ID)) || bytes.Contains(raw, []byte(rule.Event)) {
		t.Fatalf("private history record missing or contains an authored identifier: %v", err)
	}
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(recent.Sub(time.Now()))
		fixture := start(t, spec)
		state := fixture.variant.appearances[rule.ID]
		current := state.status(time.Now(), "")
		if current.State != "waiting" || current.TodayRuns != 8 || current.History.Checkpoint != "ready" || !slices.Equal(saved, current.History.Events) {
			t.Fatalf("state did not restore independently of the schedule: %+v", current)
		}
		// Expired events must disappear even when no further activations run.
		time.Sleep(appearanceEventTTL + time.Second)
		current = state.status(time.Now(), "")
		if current.TodayRuns != 0 || len(current.History.Events) != 0 {
			t.Fatalf("expired history still visible: %+v", current)
		}
		fixture.saveCheckpoint()
	})
	if raw, err := os.ReadFile(config.AppearanceCheckpointPaths(path)[0]); err != nil || bytes.Contains(raw, []byte(`"history"`)) {
		t.Fatalf("expired history was not removed from disk: %v", err)
	}
}

func TestAppearanceHistoryCheckpointPolicyDoesNotResetLiveClock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	synctest.Test(t, func(t *testing.T) {
		fixture := checkpointAppearance(t, path, 300, "once")
		test := func(enabled bool) *appearanceState {
			t.Helper()
			spec := fixture.spec
			spec.Layers = slices.Clone(spec.Layers)
			rule := *spec.Layers[1].Appearance
			rule.PersistHistory = enabled
			spec.Layers[1].Appearance = &rule
			if err := fixture.variant.apply(fixture.app, fixture.input, spec); err != nil {
				t.Fatal(err)
			}
			return fixture.variant.appearances[rule.ID]
		}
		defer fixture.saveCheckpoint()
		fixture.app.mu.Lock()
		defer fixture.app.mu.Unlock()
		old := fixture.variant.appearances["notice"]
		key := old.checkpoint.key
		old.live.anchor = -90 * time.Second
		state := test(true)
		if state != old || state.checkpoint.key != key || state.live.anchor != -90*time.Second {
			t.Fatal("enabling history reset an existing clock or changed its storage key")
		}
		state.reason = "paused"
		fixture.variant.recordAppearance(state, time.Now(), "appearance_pause")
		fixture.app.captureAppearanceCheckpoints(time.Now(), true)
		checkpoint := fixture.app.appearanceCheckpoints.lastSaved[key]
		if len(checkpoint.History.Events) != 1 {
			t.Fatal("enabled history was not captured")
		}
		state = test(false)
		if state != old || state.checkpoint.key != key || state.live.anchor != -90*time.Second || state.historyStatus(time.Now()) != nil {
			t.Fatal("disabling history reset the live clock or kept history enabled")
		}
	})
	raw, err := os.ReadFile(config.AppearanceCheckpointPaths(path)[0])
	if err != nil || !bytes.Contains(raw, []byte(`"elapsed_ns":90000000000`)) || bytes.Contains(raw, []byte(`"history"`)) {
		t.Fatalf("expected only the retained clock after disabling history: %v", err)
	}
}
