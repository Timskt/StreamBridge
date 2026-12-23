package automation

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestDirector(t *testing.T, limits DirectorLimits) *Director {
	t.Helper()
	director, err := NewDirector(limits)
	if err != nil {
		t.Fatal(err)
	}
	return director
}

func TestDirectorReconfigureRetainsDeadlinesAndAppliesPriority(t *testing.T) {
	now := time.Now()
	director, err := NewDirector(DirectorLimits{MaxActions: 8, MaxOverlays: 4})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := director.Trigger(DirectorAction{ID: "a", SceneID: "one", Mode: DirectorInsert, Priority: 10, Duration: time.Minute}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := director.Trigger(DirectorAction{ID: "b", SceneID: "two", Mode: DirectorInsert, Priority: 20, Duration: time.Minute}, now); err != nil {
		t.Fatal(err)
	}
	current, err := director.Reconfigure([]DirectorPolicy{{SceneID: "one", Priority: 30}, {SceneID: "two", Priority: 20}}, now.Add(time.Second))
	if err != nil || current.Scene == nil || current.Scene.SceneID != "one" || !current.Scene.ExpiresAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("policy reconfigure lost lifetimes or priority arbitration: %+v, %v", current, err)
	}
	if _, err := director.Reconfigure([]DirectorPolicy{{SceneID: "one", Priority: 1001}}, now.Add(2*time.Second)); err == nil {
		t.Fatal("accepted invalid policy")
	}
	if current = director.Snapshot(now.Add(2 * time.Second)); current.Scene == nil || current.Scene.SceneID != "one" || len(current.Active) != 2 {
		t.Fatal("invalid policy mutated active scenes")
	}
	current, err = director.Reconfigure([]DirectorPolicy{{SceneID: "two", Priority: 20}}, now.Add(3*time.Second))
	if err != nil || current.Scene == nil || current.Scene.SceneID != "two" || len(current.Active) != 1 {
		t.Fatalf("deleted scene did not retire its activation: %+v, %v", current, err)
	}
}

func directorAction(id string, mode DirectorMode, priority int, duration time.Duration) DirectorAction {
	return DirectorAction{ID: id, SceneID: id + "-scene", Mode: mode, Priority: priority, Duration: duration}
}

func triggerDirector(t *testing.T, director *Director, action DirectorAction, now time.Time) DirectorSnapshot {
	t.Helper()
	snapshot, err := director.Trigger(action, now)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func cancelDirector(t *testing.T, director *Director, id string, now time.Time) DirectorSnapshot {
	t.Helper()
	snapshot, err := director.Cancel(id, now)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func assertDirectorScene(t *testing.T, snapshot DirectorSnapshot, winner, restore string) {
	t.Helper()
	var got string
	if snapshot.Scene != nil {
		got = snapshot.Scene.ID
	}
	if got != winner || snapshot.RestoreSceneID != restore {
		t.Fatalf("winner = %q, restore = %q, want %q and %q", got, snapshot.RestoreSceneID, winner, restore)
	}
}

func directorIDs(activations []DirectorActivation) []string {
	ids := make([]string, len(activations))
	for i, activation := range activations {
		ids[i] = activation.ID
	}
	return ids
}

func TestDirectorPersistentReplacementAndTimedRestore(t *testing.T) {
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: 8, MaxOverlays: 4})
	assertDirectorScene(t, d.Snapshot(now), "", "")
	triggerDirector(t, d, directorAction("lobby", DirectorSet, -20, 0), now)
	assertDirectorScene(t, triggerDirector(t, d, directorAction("alert", DirectorInsert, 10, 10*time.Second), now.Add(time.Second)), "alert", "lobby-scene")
	assertDirectorScene(t, triggerDirector(t, d, directorAction("clip", DirectorInsert, 5, 20*time.Second), now.Add(2*time.Second)), "alert", "clip-scene")
	snapshot := triggerDirector(t, d, directorAction("floor", DirectorSet, -5, 0), now.Add(3*time.Second))
	assertDirectorScene(t, snapshot, "alert", "clip-scene")
	if got := directorIDs(snapshot.Active); !slices.Equal(got, []string{"floor", "clip", "alert"}) {
		t.Fatalf("active actions = %v", got)
	}
	assertDirectorScene(t, d.Snapshot(now.Add(11*time.Second)), "clip", "floor-scene")
	snapshot = d.Snapshot(now.Add(22 * time.Second))
	assertDirectorScene(t, snapshot, "floor", "")
	if !snapshot.NextDeadline.IsZero() || len(d.entries) != 1 {
		t.Fatalf("expired actions remain retained: %+v, %d entries", snapshot, len(d.entries))
	}
	assertDirectorScene(t, cancelDirector(t, d, "floor", now.Add(time.Hour)), "", "")
	if len(d.entries) != 0 {
		t.Fatal("cancelled persistent actions retained")
	}
}

func TestDirectorPriorityTiesAndOverlayPaintOrder(t *testing.T) {
	now := time.Unix(100, 0)
	for _, order := range [][]string{{"a", "m", "z"}, {"z", "m", "a"}, {"m", "a", "z"}} {
		d := newTestDirector(t, DirectorLimits{MaxActions: 8, MaxOverlays: 4})
		for _, id := range order {
			triggerDirector(t, d, directorAction(id, DirectorInsert, 10, time.Minute), now)
		}
		snapshot := d.Snapshot(now)
		assertDirectorScene(t, snapshot, "z", "m-scene")
		if got := directorIDs(snapshot.Active); !slices.Equal(got, []string{"a", "m", "z"}) {
			t.Fatalf("equal-time actions = %v", got)
		}
		// A later activation outranks a lexically greater ID at equal priority.
		assertDirectorScene(t, triggerDirector(t, d, directorAction("0", DirectorFault, 10, 0), now.Add(time.Second)), "0", "z-scene")
		triggerDirector(t, d, directorAction("overlay-z", DirectorOverlay, 20, time.Minute), now.Add(time.Second))
		triggerDirector(t, d, directorAction("overlay-a", DirectorOverlay, 20, time.Minute), now.Add(time.Second))
		snapshot = triggerDirector(t, d, directorAction("overlay-low", DirectorOverlay, -20, time.Minute), now.Add(2*time.Second))
		assertDirectorScene(t, snapshot, "0", "z-scene")
		if got := directorIDs(snapshot.Overlays); !slices.Equal(got, []string{"overlay-low", "overlay-a", "overlay-z"}) {
			t.Fatalf("overlay order = %v", got)
		}
	}
}

func TestDirectorFaultClearCancelAndTimedFault(t *testing.T) {
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: 8, MaxOverlays: 2})
	triggerDirector(t, d, directorAction("base", DirectorSet, 0, 0), now)
	triggerDirector(t, d, directorAction("insert", DirectorInsert, 10, time.Minute), now)
	triggerDirector(t, d, directorAction("fault-high", DirectorFault, 30, 0), now.Add(time.Second))
	snapshot := triggerDirector(t, d, directorAction("fault-low", DirectorFault, 20, 0), now.Add(2*time.Second))
	assertDirectorScene(t, snapshot, "fault-high", "fault-low-scene")
	assertDirectorScene(t, cancelDirector(t, d, "fault-high", now.Add(3*time.Second)), "fault-low", "insert-scene")
	assertDirectorScene(t, cancelDirector(t, d, "fault-low", now.Add(4*time.Second)), "insert", "base-scene")
	assertDirectorScene(t, cancelDirector(t, d, "insert", now.Add(5*time.Second)), "base", "")
	assertDirectorScene(t, cancelDirector(t, d, "fault-high", now.Add(5*time.Second)), "base", "")
	triggerDirector(t, d, directorAction("fault-timed", DirectorFault, 30, 2*time.Second), now.Add(5*time.Second))
	assertDirectorScene(t, d.Snapshot(now.Add(7*time.Second)), "base", "")
	triggerDirector(t, d, directorAction("fault-until-clear", DirectorFault, 30, 0), now.Add(7*time.Second))
	snapshot = d.Snapshot(now.Add(24 * time.Hour))
	assertDirectorScene(t, snapshot, "fault-until-clear", "base-scene")
	if !snapshot.Scene.ExpiresAt.IsZero() || !snapshot.NextDeadline.IsZero() {
		t.Fatal("indefinite fault acquired an expiry")
	}
}

func TestDirectorActiveIdempotenceConflictsAndRenewal(t *testing.T) {
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: 8, MaxOverlays: 4})
	base := directorAction("base", DirectorSet, 0, 0)
	triggerDirector(t, d, base, now)
	action := directorAction("clip", DirectorInsert, 10, 3*time.Second)
	triggerDirector(t, d, action, now)
	snapshot := triggerDirector(t, d, action, now.Add(2*time.Second))
	if !snapshot.Scene.ExpiresAt.Equal(now.Add(3 * time.Second)) {
		t.Fatal("idempotent active trigger extended the TTL")
	}
	for _, update := range []DirectorAction{
		{ID: action.ID, SceneID: "other", Mode: action.Mode, Priority: action.Priority, Duration: action.Duration},
		{ID: action.ID, SceneID: action.SceneID, Mode: DirectorFault, Priority: action.Priority, Duration: action.Duration},
		{ID: action.ID, SceneID: action.SceneID, Mode: action.Mode, Priority: action.Priority + 1, Duration: action.Duration},
		{ID: action.ID, SceneID: action.SceneID, Mode: action.Mode, Priority: action.Priority, Duration: action.Duration + 1},
		{ID: action.ID, SceneID: action.SceneID, Mode: action.Mode, Priority: action.Priority, Duration: action.Duration, Cooldown: time.Second},
		{ID: action.ID, SceneID: action.SceneID, Mode: action.Mode, Priority: action.Priority, Duration: action.Duration, Debounce: time.Second},
	} {
		got, err := d.Trigger(update, now.Add(2*time.Second))
		if err != ErrDirectorConflict || !reflect.DeepEqual(got, snapshot) {
			t.Fatalf("conflicting action changed state: %v, %+v", err, got)
		}
	}
	snapshot, err := d.Renew(action.ID, 5*time.Second, now.Add(2*time.Second))
	if err != nil || !snapshot.Scene.ExpiresAt.Equal(now.Add(7*time.Second)) || !snapshot.Scene.ActivatedAt.Equal(now) {
		t.Fatalf("renewal = %+v, %v", snapshot, err)
	}
	triggerDirector(t, d, action, now.Add(3*time.Second))
	assertDirectorScene(t, d.Snapshot(now.Add(6*time.Second)), "clip", "base-scene")
	assertDirectorScene(t, d.Snapshot(now.Add(7*time.Second)), "base", "")
	if _, err := d.Renew(action.ID, time.Second, now.Add(7*time.Second)); err != ErrDirectorNotActive {
		t.Fatalf("renewing expired action = %v", err)
	}
	if _, err := d.Renew(base.ID, time.Second, now.Add(7*time.Second)); err != ErrDirectorDuration {
		t.Fatalf("renewing persistent action = %v", err)
	}
	fault := directorAction("fault", DirectorFault, 20, 0)
	triggerDirector(t, d, fault, now.Add(7*time.Second))
	for _, duration := range []time.Duration{0, -1, time.Hour + 1} {
		if _, err := d.Renew(fault.ID, duration, now.Add(7*time.Second)); err != ErrDirectorDuration {
			t.Fatalf("Renew(%s) = %v", duration, err)
		}
	}
	snapshot, err = d.Renew(fault.ID, time.Second, now.Add(7*time.Second))
	if err != nil || !snapshot.Scene.ExpiresAt.Equal(now.Add(8*time.Second)) {
		t.Fatalf("giving indefinite fault a TTL = %+v, %v", snapshot, err)
	}
	assertDirectorScene(t, d.Snapshot(now.Add(8*time.Second)), "base", "")
}

func TestDirectorOverlayExpiryAndRepeatedRenewal(t *testing.T) {
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: 2, MaxOverlays: 2})
	triggerDirector(t, d, directorAction("short", DirectorOverlay, 1, time.Second), now)
	triggerDirector(t, d, directorAction("long", DirectorOverlay, 2, time.Minute), now)
	for range 100 {
		if _, err := d.Renew("long", 2*time.Second, now); err != nil {
			t.Fatal(err)
		}
	}
	if len(d.entries) != 2 {
		t.Fatal("renewals grew retained state")
	}
	snapshot := d.Snapshot(now.Add(time.Second))
	if snapshot.Scene != nil || !slices.Equal(directorIDs(snapshot.Overlays), []string{"long"}) {
		t.Fatalf("overlay expiry = %+v", snapshot)
	}
	snapshot = d.Snapshot(now.Add(2 * time.Second))
	if len(snapshot.Overlays) != 0 || len(snapshot.Active) != 0 || len(d.entries) != 0 || !snapshot.NextDeadline.IsZero() {
		t.Fatal("overlay TTL expiry retained state")
	}
}

func TestDirectorTrailingDebounceCooldownAndLatePolling(t *testing.T) {
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: 2, MaxOverlays: 1})
	triggerDirector(t, d, directorAction("base", DirectorSet, 0, 0), now)
	action := directorAction("clip", DirectorInsert, 10, 2*time.Second)
	action.Debounce, action.Cooldown = 3*time.Second, 10*time.Second
	snapshot := triggerDirector(t, d, action, now)
	assertDirectorScene(t, snapshot, "base", "")
	if len(snapshot.Pending) != 1 || !snapshot.Pending[0].ReadyAt.Equal(now.Add(3*time.Second)) || !snapshot.NextDeadline.Equal(now.Add(3*time.Second)) {
		t.Fatalf("pending action = %+v", snapshot)
	}
	snapshot = triggerDirector(t, d, action, now.Add(2*time.Second))
	if !snapshot.Pending[0].ReadyAt.Equal(now.Add(5 * time.Second)) {
		t.Fatal("repeated signal did not restart debounce")
	}
	changed := action
	changed.Priority++
	if got, err := d.Trigger(changed, now.Add(2*time.Second)); err != ErrDirectorConflict || !reflect.DeepEqual(got, snapshot) {
		t.Fatalf("conflicting pending trigger = %+v, %v", got, err)
	}
	if _, err := d.Renew(action.ID, time.Second, now.Add(2*time.Second)); err != ErrDirectorNotActive {
		t.Fatalf("renewing pending action = %v", err)
	}
	assertDirectorScene(t, d.Snapshot(now.Add(4*time.Second)), "base", "")
	snapshot = d.Snapshot(now.Add(5 * time.Second))
	assertDirectorScene(t, snapshot, "clip", "base-scene")
	if !snapshot.Scene.ActivatedAt.Equal(now.Add(5*time.Second)) || !snapshot.Scene.ExpiresAt.Equal(now.Add(7*time.Second)) || !snapshot.NextDeadline.Equal(now.Add(7*time.Second)) {
		t.Fatalf("TTL must start after debounce: %+v", snapshot)
	}
	triggerDirector(t, d, action, now.Add(6*time.Second))
	snapshot = cancelDirector(t, d, action.ID, now.Add(6*time.Second))
	assertDirectorScene(t, snapshot, "base", "")
	if !snapshot.NextDeadline.Equal(now.Add(15 * time.Second)) {
		t.Fatal("cancellation lost the remaining cooldown")
	}
	if _, err := d.Trigger(action, now.Add(6*time.Second)); err != ErrDirectorCooldown {
		t.Fatalf("trigger during cooldown = %v", err)
	}
	triggerDirector(t, d, action, now.Add(15*time.Second))
	cancelDirector(t, d, action.ID, now.Add(17*time.Second))
	// A cancelled pending trigger has never started its cooldown.
	triggerDirector(t, d, action, now.Add(17*time.Second))
	snapshot = d.Snapshot(now.Add(100 * time.Second))
	assertDirectorScene(t, snapshot, "base", "")
	if len(snapshot.Pending) != 0 || len(d.entries) != 1 || !snapshot.NextDeadline.IsZero() {
		t.Fatalf("late polling prolonged a completed action: %+v", snapshot)
	}
}

func TestDirectorCooldownIsSharedBySceneAcrossActivationIDs(t *testing.T) {
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: 4, MaxOverlays: 2})
	action := DirectorAction{ID: "request-a", SceneID: "alarm", Mode: DirectorInsert, Duration: time.Second, Cooldown: 10 * time.Second}
	triggerDirector(t, d, action, now)
	if got := d.Snapshot(now.Add(time.Second)); len(got.Active) != 0 {
		t.Fatalf("expired scene remains active: %+v", got)
	}
	other := action
	other.ID = "request-b"
	if _, err := d.Trigger(other, now.Add(2*time.Second)); err != ErrDirectorCooldown {
		t.Fatalf("new activation ID bypassed scene cooldown: %v", err)
	}
	triggerDirector(t, d, other, now.Add(10*time.Second))
}

func TestDirectorCooldownDeadlineSurvivesCommandIDReuse(t *testing.T) {
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: 4, MaxOverlays: 2})
	triggerDirector(t, d, DirectorAction{ID: "shared-id", SceneID: "alarm", Mode: DirectorInsert, Duration: time.Second, Cooldown: 10 * time.Second}, now)
	if _, err := d.Trigger(DirectorAction{ID: "shared-id", SceneID: "normal", Mode: DirectorSet}, now.Add(time.Second)); err != ErrDirectorCooldown {
		t.Fatalf("cooling action ID was reused for a different scene: %v", err)
	}
	snapshot := d.Snapshot(now.Add(time.Second))
	if !snapshot.NextDeadline.Equal(now.Add(10 * time.Second)) {
		t.Fatalf("scene cooldown deadline disappeared after ID reuse: %+v", snapshot)
	}
	if _, err := d.Trigger(DirectorAction{ID: "next", SceneID: "alarm", Mode: DirectorSet}, now.Add(2*time.Second)); err != ErrDirectorCooldown {
		t.Fatalf("new action bypassed retained scene cooldown: %v", err)
	}
	snapshot = d.Snapshot(now.Add(10 * time.Second))
	if !snapshot.NextDeadline.IsZero() || len(d.sceneCooldown) != 0 {
		t.Fatalf("expired cooldown retained a deadline: %+v", snapshot)
	}
}

func TestDirectorLatePollingMatchesTimelyPolling(t *testing.T) {
	now := time.Unix(100, 0)
	directors := []*Director{
		newTestDirector(t, DirectorLimits{MaxActions: 8, MaxOverlays: 2}),
		newTestDirector(t, DirectorLimits{MaxActions: 8, MaxOverlays: 2}),
	}
	for _, d := range directors {
		triggerDirector(t, d, directorAction("base", DirectorSet, 0, 0), now)
		for _, id := range []string{"z", "a"} {
			action := directorAction(id, DirectorSet, 0, 0)
			action.Debounce, action.Cooldown = 2*time.Second, 5*time.Second
			triggerDirector(t, d, action, now)
		}
		action := directorAction("clip", DirectorInsert, 10, time.Second)
		action.Debounce = 3 * time.Second
		triggerDirector(t, d, action, now)
	}
	assertDirectorScene(t, directors[0].Snapshot(now.Add(2*time.Second)), "z", "")
	assertDirectorScene(t, directors[0].Snapshot(now.Add(3*time.Second)), "clip", "z-scene")
	assertDirectorScene(t, directors[0].Snapshot(now.Add(4*time.Second)), "z", "")
	first := directors[0].Snapshot(now.Add(8 * time.Second))
	second := directors[1].Snapshot(now.Add(8 * time.Second))
	if !reflect.DeepEqual(first, second) || len(directors[0].entries) != 1 || len(directors[1].entries) != 1 {
		t.Fatalf("late and timely polling diverged: %+v, %+v", first, second)
	}
}

func TestDirectorLimitsAndAtomicPersistentReplacement(t *testing.T) {
	now := time.Unix(100, 0)
	for _, limits := range []DirectorLimits{{}, {MaxActions: -1, MaxOverlays: 1}, {MaxActions: 1}, {MaxActions: 1, MaxOverlays: 2}} {
		if _, err := NewDirector(limits); err != ErrDirectorLimits {
			t.Fatalf("NewDirector(%+v) = %v", limits, err)
		}
	}
	d := newTestDirector(t, DirectorLimits{MaxActions: 1, MaxOverlays: 1})
	triggerDirector(t, d, directorAction("base", DirectorSet, 0, 0), now)
	assertDirectorScene(t, triggerDirector(t, d, directorAction("next", DirectorSet, 0, 0), now), "next", "")
	if len(d.entries) != 1 {
		t.Fatal("persistent replacement exceeded the retained action limit")
	}
	pending := directorAction("pending", DirectorSet, 0, 0)
	pending.Debounce = time.Second
	if snapshot, err := d.Trigger(pending, now); err != ErrDirectorLimit {
		t.Fatalf("pending replacement exceeded action limit: %+v, %v", snapshot, err)
	}
	assertDirectorScene(t, d.Snapshot(now), "next", "")

	d = newTestDirector(t, DirectorLimits{MaxActions: 4, MaxOverlays: 1})
	overlay := directorAction("overlay", DirectorOverlay, 0, time.Second)
	overlay.Debounce = time.Second
	before := triggerDirector(t, d, overlay, now)
	if snapshot, err := d.Trigger(directorAction("other", DirectorOverlay, 0, time.Second), now); err != ErrDirectorOverlayLimit || !reflect.DeepEqual(before, snapshot) {
		t.Fatalf("pending overlay failed to reserve capacity: %+v, %v", snapshot, err)
	}
	cancelDirector(t, d, overlay.ID, now)
	triggerDirector(t, d, directorAction("other", DirectorOverlay, 0, time.Second), now)
	// At exact TTL expiry the freed overlay slot is immediately reusable.
	triggerDirector(t, d, directorAction("third", DirectorOverlay, 0, time.Second), now.Add(time.Second))

	d = newTestDirector(t, DirectorLimits{MaxActions: 1, MaxOverlays: 1})
	cooling := directorAction("cooling", DirectorFault, 0, 0)
	cooling.Cooldown = time.Second
	triggerDirector(t, d, cooling, now)
	cancelDirector(t, d, cooling.ID, now)
	if _, err := d.Trigger(directorAction("other", DirectorSet, 0, 0), now); err != ErrDirectorLimit {
		t.Fatalf("cooldown record escaped action bound: %v", err)
	}
	triggerDirector(t, d, directorAction("other", DirectorSet, 0, 0), now.Add(time.Second))
	if len(d.entries) != 1 {
		t.Fatal("expired cooldown quota was not reclaimed")
	}
}

func TestDirectorInputValidation(t *testing.T) {
	valid := directorAction("action", DirectorInsert, 0, time.Second)
	for name, mutate := range map[string]func(*DirectorAction){
		"empty ID":          func(a *DirectorAction) { a.ID = "" },
		"empty scene":       func(a *DirectorAction) { a.SceneID = "" },
		"long ID":           func(a *DirectorAction) { a.ID = strings.Repeat("a", 129) },
		"long scene":        func(a *DirectorAction) { a.SceneID = strings.Repeat("s", 129) },
		"path ID":           func(a *DirectorAction) { a.ID = "../scene" },
		"path scene":        func(a *DirectorAction) { a.SceneID = "x/y" },
		"dot ID":            func(a *DirectorAction) { a.ID = "." },
		"parent scene":      func(a *DirectorAction) { a.SceneID = ".." },
		"network scene":     func(a *DirectorAction) { a.SceneID = "https://example.test/a" },
		"space ID":          func(a *DirectorAction) { a.ID = "a b" },
		"NUL ID":            func(a *DirectorAction) { a.ID = "a\x00b" },
		"non-ASCII ID":      func(a *DirectorAction) { a.ID = "场景" },
		"unknown mode":      func(a *DirectorAction) { a.Mode = "ptz" },
		"low priority":      func(a *DirectorAction) { a.Priority = -1001 },
		"high priority":     func(a *DirectorAction) { a.Priority = 1001 },
		"negative TTL":      func(a *DirectorAction) { a.Duration = -1 },
		"zero insert TTL":   func(a *DirectorAction) { a.Duration = 0 },
		"long TTL":          func(a *DirectorAction) { a.Duration = time.Hour + 1 },
		"set with TTL":      func(a *DirectorAction) { a.Mode = DirectorSet },
		"zero overlay TTL":  func(a *DirectorAction) { a.Mode, a.Duration = DirectorOverlay, 0 },
		"negative cooldown": func(a *DirectorAction) { a.Cooldown = -1 },
		"long cooldown":     func(a *DirectorAction) { a.Cooldown = 10*time.Minute + 1 },
		"negative debounce": func(a *DirectorAction) { a.Debounce = -1 },
		"long debounce":     func(a *DirectorAction) { a.Debounce = time.Minute + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			action := valid
			mutate(&action)
			if err := ValidateDirectorAction(action); err != ErrDirectorAction {
				t.Fatalf("ValidateDirectorAction(%+v) = %v", action, err)
			}
			d := newTestDirector(t, DirectorLimits{MaxActions: 1, MaxOverlays: 1})
			if snapshot, err := d.Trigger(action, time.Time{}); err != ErrDirectorAction || len(snapshot.Active) != 0 || len(snapshot.Pending) != 0 || len(d.entries) != 0 {
				t.Fatalf("invalid action mutated state: %+v, %v", snapshot, err)
			}
		})
	}
	for _, mode := range []DirectorMode{DirectorSet, DirectorInsert, DirectorOverlay, DirectorFault} {
		action := DirectorAction{ID: strings.Repeat("a", 128), SceneID: "scene.A_z-1", Mode: mode, Priority: -1000, Cooldown: 10 * time.Minute, Debounce: time.Minute}
		if mode != DirectorSet {
			action.Duration = time.Hour
		}
		if err := ValidateDirectorAction(action); err != nil {
			t.Fatalf("valid boundary action = %v", err)
		}
		action.Priority = 1000
		if err := ValidateDirectorAction(action); err != nil {
			t.Fatalf("positive boundary priority = %v", err)
		}
	}
	d := newTestDirector(t, DirectorLimits{MaxActions: 1, MaxOverlays: 1})
	if _, err := d.Cancel("../x", time.Time{}); err != ErrDirectorAction {
		t.Fatalf("invalid cancel ID = %v", err)
	}
	if _, err := d.Renew("../x", time.Second, time.Time{}); err != ErrDirectorAction {
		t.Fatalf("invalid renew ID = %v", err)
	}
}

func TestDirectorSnapshotIsolationAndJSON(t *testing.T) {
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: 4, MaxOverlays: 2})
	triggerDirector(t, d, directorAction("base", DirectorSet, 0, 0), now)
	triggerDirector(t, d, directorAction("overlay", DirectorOverlay, 1, time.Minute), now)
	pending := directorAction("pending", DirectorInsert, 2, time.Minute)
	pending.Debounce = time.Second
	want := triggerDirector(t, d, pending, now)
	snapshot := d.Snapshot(now)
	snapshot.Scene.SceneID = "changed-scene"
	snapshot.Active[0].ID = "changed-action"
	snapshot.Overlays[0].SceneID = "changed-overlay"
	snapshot.Pending[0].SceneID = "changed-pending"
	if got := d.Snapshot(now); !reflect.DeepEqual(got, want) {
		t.Fatalf("snapshot mutation reached runtime: %+v", got)
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"scene", "active", "overlays", "pending", "next_deadline"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("JSON missing %q in %s", key, encoded)
		}
	}
	var scene map[string]json.RawMessage
	if err := json.Unmarshal(decoded["scene"], &scene); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "scene", "mode", "priority", "activated_at"} {
		if _, ok := scene[key]; !ok {
			t.Fatalf("scene JSON missing %q in %s", key, decoded["scene"])
		}
	}
	for _, key := range []string{"expires_at", "ready_at", "SceneID"} {
		if _, ok := scene[key]; ok {
			t.Fatalf("scene JSON unexpectedly includes %q", key)
		}
	}
}

func TestDirectorClampsStaleTimes(t *testing.T) {
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: 2, MaxOverlays: 1})
	d.Snapshot(now.Add(10 * time.Second))
	snapshot := triggerDirector(t, d, directorAction("clip", DirectorInsert, 0, time.Second), now)
	if !snapshot.Scene.ActivatedAt.Equal(now.Add(10*time.Second)) || !snapshot.Scene.ExpiresAt.Equal(now.Add(11*time.Second)) {
		t.Fatalf("stale trigger rewound effective time: %+v", snapshot)
	}
	if got := d.Snapshot(now); !reflect.DeepEqual(got, snapshot) {
		t.Fatal("stale snapshot changed the active action")
	}
	assertDirectorScene(t, d.Snapshot(now.Add(11*time.Second)), "", "")
	assertDirectorScene(t, d.Snapshot(now), "", "")
}

func TestDirectorConcurrentAccess(t *testing.T) {
	const workers = 12
	now := time.Unix(100, 0)
	d := newTestDirector(t, DirectorLimits{MaxActions: workers + 1, MaxOverlays: workers})
	triggerDirector(t, d, directorAction("base", DirectorSet, -100, 0), now)
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Go(func() {
			mode := DirectorInsert
			if worker%2 == 0 {
				mode = DirectorOverlay
			}
			action := directorAction(fmt.Sprint("worker-", worker), mode, worker, time.Minute)
			for range 50 {
				if _, err := d.Trigger(action, now); err != nil {
					t.Error(err)
					return
				}
				snapshot := d.Snapshot(now)
				if len(snapshot.Active) > workers+1 || len(snapshot.Overlays) > workers {
					t.Error("concurrent operations exceeded limits")
					return
				}
				if _, err := d.Renew(action.ID, time.Minute, now); err != nil {
					t.Error(err)
					return
				}
				if _, err := d.Cancel(action.ID, now); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	snapshot := d.Snapshot(now)
	assertDirectorScene(t, snapshot, "base", "")
	if len(snapshot.Active) != 1 || len(snapshot.Overlays) != 0 || len(snapshot.Pending) != 0 || len(d.entries) != 1 {
		t.Fatalf("concurrent cycles retained inactive state: %+v", snapshot)
	}
}

func BenchmarkDirectorIdleSnapshot(b *testing.B) {
	d, err := NewDirector(DirectorLimits{MaxActions: 32, MaxOverlays: 16})
	if err != nil {
		b.Fatal(err)
	}
	now := time.Now()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		d.Snapshot(now)
	}
}
