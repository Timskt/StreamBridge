//go:build !lite && !liteweb

package app

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/config"
)

func TestAppearanceVariableDebounceCancelAndExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const key = "business:count"
		rule := &config.AppearanceRule{ID: "counter", Mode: "variable", DebounceMS: 100,
			Variable: &config.AppearanceCondition{Key: key, Operator: "gt", Value: "9007199254740992"}}
		mask := config.FilterLayer{Type: "mask", FullFrame: true}
		spec := config.Filter{ID: "main", Layers: []config.FilterLayer{mask, {Type: "clock", Appearance: rule}}}
		g, in := detectionGateway(t, spec, config.Filter{ID: "other"})
		g.cfg = &config.Config{Filters: []config.Filter{spec}}
		g.retainAppearanceBindings()
		v, other := in.variants[spec.ID], in.variants["other"].done
		output := v.output
		read := func(want string, layers int) AppearanceStatus {
			t.Helper()
			status, err := g.AppearanceStatus("cam", spec.ID)
			if err != nil || len(status.Appearances) != 1 || status.Appearances[0].State != want {
				t.Fatalf("rule state want %s: %+v, %v", want, status.Appearances, err)
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			if len(v.applied.Layers) != layers || v.applied.Layers[0] != mask || v.output != output || in.variants["other"].done != other {
				t.Fatalf("unexpected applied layers or shared output: %+v", v.applied.Layers)
			}
			return status.Appearances[0]
		}
		set := func(raw string) {
			g.UpdateAppearanceVariable(key, AppearanceValue{JSON: json.RawMessage(raw), ExpiresAt: time.Now().Add(time.Second)})
		}
		set("9007199254740992")
		read("waiting", 1)
		set("9007199254740993")
		read("pending", 1)
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		read("active", 2)
		cmd := AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule.ID, Action: "cancel"}
		if _, err := g.Appearance(cmd); err != nil {
			t.Fatal(err)
		}
		set("9007199254740994")
		read("suppressed", 1)
		set("0")
		read("waiting", 1)
		set("9007199254740993")
		time.Sleep(100 * time.Millisecond)
		synctest.Wait()
		read("active", 2)
		time.Sleep(900 * time.Millisecond)
		synctest.Wait()
		if expiry := read("waiting", 1); expiry.Reason != "trigger_cleared" {
			t.Fatalf("TTL did not clear the layer and timer: %+v", expiry)
		}
		g.mu.Lock()
		defer g.mu.Unlock()
		if v.director.timer != nil {
			t.Fatal("expired variable left a timer")
		}
	})
}

func TestAppearanceFinitePlaybackWaitsForAdmissionAndRestores(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rule := &config.AppearanceRule{ID: "insert", Mode: "manual", Playback: "once"}
		mask := config.FilterLayer{Type: "mask", Width: 16, Height: 16}
		spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "video", File: "clip.mp4", FullFrame: true, Appearance: rule}, mask}}
		g, in := detectionGateway(t, spec, config.Filter{ID: "occupant"})
		v := in.variants[spec.ID]
		busy, ok := in.variants["occupant"].output.SubscribeUnits(t.Context())
		if !ok {
			t.Fatal("cannot attach occupant")
		}
		defer busy.Stop()
		synctest.Wait()
		trigger := AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule.ID, Action: "trigger"}
		current, err := g.Appearance(trigger)
		if err != nil || len(current.Appearances) != 1 || current.Appearances[0].Output != "idle" || v.appearanceWatch == nil {
			t.Fatalf("finite activation must remain idle without a viewer: %+v %v", current, err)
		}
		check := func(state, result string) {
			t.Helper()
			current, err := g.AppearanceStatus("cam", spec.ID)
			status := current.Appearances[0]
			if err != nil || status.State != state || status.Reason != result {
				t.Fatalf("want %s/%s: %+v, %v", state, result, status, err)
			}
		}
		startupDeadline := func() time.Time {
			g.mu.Lock()
			defer g.mu.Unlock()
			return v.appearances[rule.ID].startDeadline
		}
		watching := func() bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			return v.appearanceWatch != nil
		}
		time.Sleep(appearanceStartupLimit + time.Second)
		synctest.Wait()
		check("active", "manual")
		view, ok := v.output.SubscribeUnits(t.Context())
		if !ok {
			t.Fatal("cannot attach viewer")
		}
		defer view.Stop()
		synctest.Wait()
		time.Sleep(appearanceStartupLimit + time.Second)
		synctest.Wait()
		check("active", "manual")
		if !startupDeadline().IsZero() || g.filterLimiter.Snapshot().Waiting != 1 {
			t.Fatal("queued playback armed a start deadline")
		}
		busy.Stop()
		synctest.Wait()
		if startupDeadline().IsZero() {
			t.Fatal("admission did not arm first-frame deadline")
		}
		time.Sleep(appearanceStartupLimit)
		synctest.Wait()
		check("waiting", "startup_timeout")
		g.mu.Lock()
		restored := reflect.DeepEqual(v.applied.Layers, []config.FilterLayer{mask})
		g.mu.Unlock()
		if watching() || !restored || !v.output.Active() {
			t.Fatal("startup failure did not restore the masked output and stop watching")
		}

		if _, err := g.Appearance(trigger); err != nil {
			t.Fatal(err)
		}
		g.mu.Lock()
		spec.Layers = []config.FilterLayer{mask}
		err = v.apply(g, in, spec)
		g.mu.Unlock()
		synctest.Wait()
		status, readErr := g.AppearanceStatus("cam", spec.ID)
		if err != nil || readErr != nil || len(status.Appearances) != 0 || watching() || !v.output.Active() {
			t.Fatalf("removing the last rule retired the subscription or leaked a watcher: %+v %v %v", status, err, readErr)
		}
	})
}

func TestAppearanceWindowKeepsStatusAlignedWithScheduledLayers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().UTC()
		start := now.Truncate(time.Minute).Add(time.Minute)
		end := start.Add(time.Minute)
		rule := &config.AppearanceRule{ID: "scheduled", Mode: "manual"}
		spec := config.Filter{ID: "main", Scenes: []config.FilterScene{{
			Schedule: config.Schedule{TimeZone: "UTC", Start: start.Format("15:04"), End: end.Format("15:04"),
				IncludeDates: []string{start.Format("2006-01-02")}},
			Layers: []config.FilterLayer{{Type: "clock", Appearance: rule}},
		}}}
		g, in := detectionGateway(t, spec)
		v := in.variants[spec.ID]
		applied := func() (layers int, armed bool) {
			g.mu.Lock()
			defer g.mu.Unlock()
			return len(v.applied.Layers), v.director.timer != nil
		}
		status, err := g.Appearance(AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule.ID, Action: "trigger"})
		if layers, _ := applied(); err != nil || status.Appearances[0].Output != "gated" || layers != 0 {
			t.Fatalf("out-of-window layer unexpectedly active: %+v %v", status, err)
		}
		time.Sleep(start.Sub(now))
		synctest.Wait()
		status, err = g.AppearanceStatus("cam", spec.ID)
		if layers, _ := applied(); err != nil || status.Appearances[0].Output != "idle" || layers != 1 {
			t.Fatalf("rule status and render did not advance together: %+v %v", status, err)
		}
		time.Sleep(end.Sub(start))
		synctest.Wait()
		status, err = g.AppearanceStatus("cam", spec.ID)
		if layers, armed := applied(); err != nil || status.Appearances[0].Output != "gated" || layers != 0 || armed {
			t.Fatalf("window close left applied layers or an active timer: %+v %v", status, err)
		}
	})
}

func TestAppearanceExplicitSceneRestoresScheduledCandidate(t *testing.T) {
	rule := &config.AppearanceRule{ID: "insert", Mode: "event", Event: "alarm", DurationSeconds: 30}
	spec := config.Filter{ID: "main", DirectorScenes: []config.DirectorScene{
		{ID: "base", Layers: []config.FilterLayer{{Type: "clock"}}},
		{ID: "insert", Priority: 10, Appearance: rule, Layers: []config.FilterLayer{{Type: "text", Text: "alarm"}}},
		{ID: "urgent", Priority: 90, Layers: []config.FilterLayer{{Type: "text", Text: "urgent"}}},
	}}
	g, in := detectionGateway(t, spec)
	v := in.variants[spec.ID]
	if _, err := g.DirectScene(DirectorCommand{Source: "cam", Filter: spec.ID, Action: "trigger", ID: "base", Scene: "base", Mode: "set"}); err != nil {
		t.Fatal(err)
	}
	trigger := AppearanceCommand{Source: "cam", Filter: spec.ID, Rule: rule.ID, Action: "trigger", Event: rule.Event}
	if status, err := g.Appearance(trigger); err != nil || status.Scene != "insert" || status.RestoreScene != "base" {
		t.Fatalf("event rule did not win over the base scene: %+v, %v", status, err)
	}
	if status, err := g.DirectScene(DirectorCommand{Source: "cam", Filter: spec.ID, Action: "trigger", ID: "urgent", Scene: "urgent", Mode: "insert", TTLSeconds: 10}); err != nil || status.Scene != "urgent" || status.Appearances[0].Output != "gated" {
		t.Fatalf("higher priority scene did not gate the rule: %+v, %v", status, err)
	}
	if status, err := g.DirectScene(DirectorCommand{Source: "cam", Filter: spec.ID, Action: "cancel", ID: "urgent"}); err != nil || status.Scene != "insert" || v.applied.Layers[0].Text != "alarm" {
		t.Fatalf("rule did not regain its active scene: %+v, %v", status, err)
	}
	if status, err := g.DirectScene(DirectorCommand{Source: "cam", Filter: spec.ID, Action: "trigger", ID: "explicit", Scene: "insert", Mode: "insert", TTLSeconds: 10}); err != nil || status.Activation != "explicit" || len(status.Active) != 2 {
		t.Fatalf("explicit and rule activation duplicated the scene: %+v, %v", status, err)
	}
	if status, err := g.DirectScene(DirectorCommand{Source: "cam", Filter: spec.ID, Action: "cancel", ID: "explicit"}); err != nil || status.Activation != "appearance.insert" || len(status.Active) != 2 {
		t.Fatalf("cancelling explicit activation did not restore the rule: %+v, %v", status, err)
	}
	if context.Cause(v.ctx) != nil {
		t.Fatal("scene changes closed the rendition")
	}
}
