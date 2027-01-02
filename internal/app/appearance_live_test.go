//go:build !lite && !liteweb

package app

import (
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

type liveAppearanceFixture struct {
	t       *testing.T
	app     *Gateway
	input   *input
	variant *variant
	spec    config.Filter
}

func newLiveAppearance(t *testing.T, live config.AppearanceLiveDuration, seconds int) liveAppearanceFixture {
	t.Helper()
	spec := config.Filter{ID: "main", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}, {Type: "clock", Appearance: &config.AppearanceRule{
		ID: "notice", Mode: "live_duration", DurationSeconds: seconds, LiveDuration: &live,
	}}}}
	gateway, source := detectionGateway(t, spec)
	return liveAppearanceFixture{t, gateway, source, source.variants[spec.ID], spec}
}

func (f liveAppearanceFixture) write(target media.DeliveryTarget, sub media.Subscriber) {
	f.t.Helper()
	if err := f.variant.output.Publish(media.PSFrame{Payload: []byte{1}, Codec: media.CodecH264, Marker: true, Random: true}); err != nil {
		f.t.Fatal(err)
	}
	select {
	case frame := <-sub.C:
		sub.PublicationGuard(f.t.Context(), frame).VideoDelivered(target)
		frame.Release()
	default:
		f.t.Fatal("test subscriber did not receive a frame")
	}
}

func (f liveAppearanceFixture) status(state string, elapsed, runs int) AppearanceLiveDurationStatus {
	f.t.Helper()
	synctest.Wait()
	current, err := f.app.AppearanceStatus("cam", f.spec.ID)
	if err != nil || len(current.Appearances) != 1 {
		f.t.Fatalf("appearance status: %+v, %v", current.Appearances, err)
	}
	entry := current.Appearances[0]
	if entry.State != state || entry.LiveDuration == nil || entry.LiveDuration.ElapsedSeconds != elapsed || entry.LiveDuration.Runs != runs {
		f.t.Fatalf("want %s at %d seconds and %d runs, got %s %+v", state, elapsed, runs, entry.State, entry.LiveDuration)
	}
	return *entry.LiveDuration
}

func TestAppearanceLiveDurationOneHourAcrossOutputs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fixture := newLiveAppearance(t, config.AppearanceLiveDuration{AfterSeconds: 3600}, 2)
		out := fixture.variant.output
		preview := out.Subscribe(t.Context())
		defer preview.Stop()
		time.Sleep(time.Hour)
		if state := fixture.status("waiting", 0, 0); state.PauseReason != "no_live_output" || len(state.Targets) != 0 {
			t.Fatalf("preview counted as a network output: %+v", state)
		}
		one, two := out.Subscribe(t.Context()), out.Subscribe(t.Context())
		defer one.Stop()
		defer two.Stop()
		first := media.DeliveryTarget{Protocol: "gb28181", ID: "first"}
		second := media.DeliveryTarget{Protocol: "gb28181", ID: "second"}
		fixture.write(first, one)
		for range 1800 {
			time.Sleep(time.Second)
			fixture.write(first, one)
		}
		fixture.write(second, two)
		time.Sleep(time.Second)
		fixture.write(first, one)
		fixture.write(second, two)
		if state := fixture.status("waiting", 1801, 0); !slices.Equal(state.Targets, []media.DeliveryTarget{first, second}) {
			t.Fatalf("two overlapping receivers counted incorrectly: %+v", state)
		}
		one.Stop()
		for range 1798 {
			time.Sleep(time.Second)
			fixture.write(second, two)
		}
		if state := fixture.status("waiting", 3599, 0); state.RemainingSeconds == nil || *state.RemainingSeconds != 1 {
			t.Fatalf("unexpected threshold: %+v", state)
		}
		time.Sleep(time.Second)
		fixture.write(second, two)
		fixture.status("active", 0, 1)
		if out != fixture.variant.output || len(fixture.variant.applied.Layers) != 2 || fixture.variant.applied.Layers[0].Type != "mask" {
			t.Fatal("trigger changed the output or removed the mask")
		}
		two.Stop()
		time.Sleep(time.Minute)
		fixture.status("finished", 0, 1)
		if len(fixture.variant.applied.Layers) != 1 || fixture.variant.appearanceWatch != nil {
			t.Fatal("once-only rule kept its layer or watcher")
		}
	})
}

func TestAppearanceLiveDurationDisconnectAndRepeat(t *testing.T) {
	for _, test := range []struct {
		continuity, repeat string
		elapsed, advance   int
	}{
		{"cumulative", "interval", 1, 1},
		{"continuous", "after_finish", 0, 2},
	} {
		t.Run(test.continuity, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fixture := newLiveAppearance(t, config.AppearanceLiveDuration{AfterSeconds: 2, Repeat: test.repeat,
					Continuity: test.continuity, IntervalSeconds: 2, MaxRuns: 2}, 3)
				out := fixture.variant.output
				target := media.DeliveryTarget{Protocol: "rtsp", ID: "/live"}
				one := out.Subscribe(t.Context())
				fixture.write(target, one)
				time.Sleep(time.Second)
				fixture.write(target, one)
				one.Stop()
				time.Sleep(time.Minute)
				if state := fixture.status("waiting", test.elapsed, 0); state.PauseReason != "no_live_output" {
					t.Fatalf("expected paused clock: %+v", state)
				}
				two := out.Subscribe(t.Context())
				defer two.Stop()
				fixture.write(target, two)
				for range test.advance {
					time.Sleep(time.Second)
					fixture.write(target, two)
				}
				fixture.status("active", 0, 1)
				time.Sleep(time.Second)
				fixture.write(target, two)
				time.Sleep(time.Second)
				fixture.write(target, two)
				if test.repeat == "interval" {
					fixture.status("active", 2, 1)
				} else {
					fixture.status("active", 0, 1)
				}
				_, err := fixture.app.Appearance(AppearanceCommand{Source: "cam", Filter: fixture.spec.ID, Rule: "notice", Action: "cancel"})
				if err != nil {
					t.Fatal(err)
				}
				if test.repeat == "after_finish" {
					fixture.status("suppressed", 0, 1)
					for range 2 {
						time.Sleep(time.Second)
						fixture.write(target, two)
					}
				}
				fixture.status("active", 0, 2)
				two.Stop()
				time.Sleep(5 * time.Second)
				fixture.status("finished", 0, 2)
			})
		})
	}
}

func TestAppearanceLiveDurationSelectedOutput(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		selected := config.AppearanceOutput{Protocol: "rtsp", ID: "/primary"}
		fixture := newLiveAppearance(t, config.AppearanceLiveDuration{AfterSeconds: 3, Output: &selected}, 2)
		v := fixture.variant
		synctest.Wait()
		if v.director.liveClock != nil || v.appearances["notice"].live.clock == nil {
			t.Fatal("a selected-only rule did not get its own clock")
		}
		other := v.output.Subscribe(t.Context())
		defer other.Stop()
		secondary := media.DeliveryTarget{Protocol: "rtsp", ID: "/secondary"}
		for range 5 {
			fixture.write(secondary, other)
			time.Sleep(time.Second)
		}
		status := fixture.status("waiting", 0, 0)
		if status.Output == nil || *status.Output != selected || status.PauseReason != "no_live_output" || len(status.Targets) != 0 {
			t.Fatalf("another output advanced the selected rule: %+v", status)
		}
		primary := media.DeliveryTarget(selected)
		one := v.output.Subscribe(t.Context())
		fixture.write(primary, one)
		time.Sleep(time.Second)
		fixture.write(primary, one)
		one.Stop()
		time.Sleep(time.Second)
		fixture.write(secondary, other)
		fixture.status("waiting", 1, 0)

		command := AppearanceCommand{Source: "cam", Filter: "main", Rule: "notice", Action: "pause"}
		if _, err := fixture.app.Appearance(command); err != nil {
			t.Fatal(err)
		}
		two := v.output.Subscribe(t.Context())
		defer two.Stop()
		for range 5 {
			fixture.write(primary, two)
			time.Sleep(time.Second)
		}
		fixture.status("paused", 1, 0)
		command.Action = "resume"
		if _, err := fixture.app.Appearance(command); err != nil {
			t.Fatal(err)
		}
		fixture.write(primary, two)
		time.Sleep(time.Second)
		fixture.write(primary, two)
		status = fixture.status("waiting", 2, 0)
		if !slices.Equal(status.Targets, []media.DeliveryTarget{primary}) {
			t.Fatalf("status includes writers outside the selected scope: %+v", status)
		}
		time.Sleep(time.Second)
		fixture.write(primary, two)
		fixture.status("active", 0, 1)
		time.Sleep(2 * time.Second)
		fixture.status("finished", 0, 1)
		if v.output.DeliveryClock(primary) != nil || v.appearanceWatch != nil {
			t.Fatal("completed selected rule did not release its delivery clock")
		}
	})
}

func TestAppearanceDeliveryClockSharedUntilLastRuleFinishes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		welcome := &config.AppearanceRule{ID: "welcome", Mode: "live_start", DurationSeconds: 1}
		notice := &config.AppearanceRule{ID: "notice", Mode: "live_duration", DurationSeconds: 1,
			LiveDuration: &config.AppearanceLiveDuration{AfterSeconds: 2}}
		last := &config.AppearanceRule{ID: "last", Mode: "live_duration", DurationSeconds: 1,
			LiveDuration: &config.AppearanceLiveDuration{AfterSeconds: 4}}
		mask := config.FilterLayer{Type: "mask", FullFrame: true}
		spec := config.Filter{ID: "main", Layers: []config.FilterLayer{
			mask, {Type: "text", Text: "welcome", Appearance: welcome},
			{Type: "text", Text: "notice", Appearance: notice}, {Type: "text", Text: "last", Appearance: last},
		}}
		g, in := detectionGateway(t, spec)
		v := in.variants[spec.ID]
		fixture := liveAppearanceFixture{t, g, in, v, spec}
		synctest.Wait()
		clock := v.director.liveClock
		if clock == nil || v.appearances[notice.ID].live.clock != clock || v.appearances[last.ID].live.clock != clock {
			t.Fatal("delivery rules did not share a clock")
		}
		sub := v.output.Subscribe(t.Context())
		defer sub.Stop()
		for second, visible := range []string{"welcome", "", "notice", "", "last", "", ""} {
			if second > 0 {
				time.Sleep(time.Second)
			}
			fixture.write(media.DeliveryTarget{Protocol: "rtsp", ID: "/live"}, sub)
			synctest.Wait()
			layers := v.applied.Layers
			if len(layers) == 0 || layers[0] != mask || visible == "" && len(layers) != 1 ||
				visible != "" && (len(layers) != 2 || layers[1].Text != visible) {
				t.Fatalf("second %d: want mask and %q, got %+v", second, visible, layers)
			}
			if second == 3 && (v.appearances[notice.ID].live.clock != nil || v.director.liveClock != clock || v.appearances[last.ID].live.clock != clock) {
				t.Fatal("finishing the first duration rule retired the shared clock or retained the spent rule")
			}
		}
		if v.director.liveClock != nil || v.appearanceWatch != nil || v.director.timer != nil || v.appearances[last.ID].live.clock != nil {
			t.Fatal("the last expired rule retained delivery tracking, a watcher or a timer")
		}
		if v.appearanceEpoch != 3 {
			t.Fatalf("want exactly three activations, got %d", v.appearanceEpoch)
		}
	})
}
