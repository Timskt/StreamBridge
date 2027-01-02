//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"errors"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestProgramTrialPairAndLivePreemption(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	baseline := len(workers)
	parent := New(config.Source{ID: "lineup", VirtualSource: &config.VirtualSource{File: "local.mp4", Clock: "resume"}}, 1, media.NewFanout(4), nil)
	id := [32]byte{1}
	original, clock, endOriginal, err := parent.TrialInput(ctx, id, true)
	if err != nil {
		t.Fatal(err)
	}
	defer endOriginal()
	other := New(parent.config, 2, media.NewFanout(4), nil)
	for _, denied := range []struct {
		source   *Source
		pair     [32]byte
		original bool
	}{
		{parent, [32]byte{2}, false}, {parent, [32]byte{}, false}, {other, id, false}, {parent, id, true},
	} {
		if _, _, release, err := denied.source.TrialInput(ctx, denied.pair, denied.original); !errors.Is(err, ErrViewerCapacity) {
			if release != nil {
				release()
			}
			t.Fatalf("unexpected trial pairing: %v", err)
		}
	}
	for range 3 {
		effect, sameClock, release, err := parent.TrialInput(ctx, id, false)
		if err != nil {
			t.Fatal(err)
		}
		if effect != original || sameClock != clock || len(workers) != baseline+1 || parent.output.Active() || parent.Starts() != 0 {
			t.Error("comparison started a second input, consumed the formal channel or reserved two workers")
		}
		release()
		if clock.Err() != nil {
			t.Fatal("effect replacement stopped reference")
		}
	}
	viewer := New(config.Source{ID: "direct", VirtualSource: &config.VirtualSource{File: "local.mp4", Clock: "viewer"}}, 3, media.NewFanout(4), nil)
	_, first, err := viewer.NewViewer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	if clock.Err() != nil {
		t.Fatal("trial was preempted despite spare capacity")
	}
	_, second, err := viewer.NewViewer(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer second()
	if clock.Err() == nil || len(workers) != cap(workers) {
		t.Fatal("two formal viewers did not replace speculative work")
	}
	if _, _, release, err := parent.TrialInput(ctx, id, true); !errors.Is(err, ErrViewerCapacity) {
		if release != nil {
			release()
		}
		t.Fatalf("trial bypassed full live capacity: %v", err)
	}
	first()
	second()
	endOriginal()
	if len(workers) != baseline {
		t.Fatalf("baseline %d, workers after closure %d", baseline, len(workers))
	}
}

func TestProgramTrialRevokedByBindings(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	base := config.VirtualItem{File: "local.mp4", Filter: "protected", Condition: &config.AppearanceCondition{Key: "web:play", Operator: "eq", Value: "true"}}
	parent := New(config.Source{ID: "lineup", VirtualSource: &config.VirtualSource{Playlist: []config.VirtualItem{base}}}, 1, media.NewFanout(4), nil)
	defer parent.conditions.close()
	apply := func(x int) {
		parent.SetProgramFilters([]config.VirtualItem{base}, map[string]config.Filter{"protected": {ID: "protected", Layers: []config.FilterLayer{{Type: "mask", X: x, Width: 16, Height: 16}}}})
	}
	apply(0)
	set := func(value string) {
		parent.SetProgramVariables(nil, func(string) ([]byte, time.Time) { return []byte(value), time.Now().Add(time.Minute) })
	}
	set("true")
	for _, revoke := range []func(){func() { apply(16) }, func() { parent.SetInputs(map[string]*media.Fanout{"camera/mask": media.NewFanout(4)}) }, func() { set("false") }} {
		_, clock, release, err := parent.TrialInput(ctx, [32]byte{}, false)
		if err != nil {
			t.Fatal(err)
		}
		set("true")
		if clock.Err() != nil {
			t.Error("renewal interrupted a still-valid trial")
		}
		revoke()
		if clock.Err() == nil {
			t.Error("revoked binding retained the old trial")
		}
		release()
	}
}
