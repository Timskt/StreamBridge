//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"errors"
	"image/color"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestConditionalProgramFailClosedAndResumes(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	writeProgramRatePicture(t, filepath.Join(directory, "red.png"), color.RGBA{R: 255, A: 255})
	writeProgramRatePicture(t, filepath.Join(directory, "blue.png"), color.RGBA{B: 255, A: 255})
	for _, backup := range []string{"", "blue.png"} {
		t.Run(map[bool]string{true: "backup", false: "black"}[backup != ""], func(t *testing.T) {
			baseline := len(workers)
			ctx, cancel := context.WithTimeout(t.Context(), 9*time.Second)
			defer cancel()
			spec := config.VirtualSource{Width: 80, Height: 48, FPS: 10, BitrateKbps: 300, Audio: "g711a", BackupFile: backup, EndAction: "hold",
				Playlist: []config.VirtualItem{{File: "red.png", DurationMS: 6000, Condition: &config.AppearanceCondition{
					Not: &config.AppearanceCondition{Key: "business:block", Operator: "eq", Value: "true"},
				}}}}
			output := media.NewFanout(32)
			history := media.NewHistoryRing(media.HistoryLimits{MaxFrames: 150, MaxBytes: 1 << 20})
			source := New(config.Source{ID: "local", VirtualSource: &spec, IdleTimeoutSecs: 1}, 7, output, history)
			done := make(chan error, 1)
			go func() { done <- source.Run(ctx) }()
			defer func() {
				cancel()
				select {
				case err := <-done:
					if !errors.Is(err, context.Canceled) {
						t.Error(err)
					}
				case <-time.After(2 * time.Second):
					t.Error("conditional program did not stop")
				}
			}()
			sub, ok := output.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe")
			}
			defer sub.Stop()
			until := func(state string) {
				t.Helper()
				for deadline := time.Now().Add(2 * time.Second); source.Snapshot().State != state; {
					if !time.Now().Before(deadline) {
						t.Fatalf("wanted %s, got %+v", state, source.Snapshot())
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			if backup == "" {
				until("scheduled")
				if source.Starts() != 0 || source.PID() != 0 || len(workers) != baseline || len(sub.C) != 0 {
					t.Fatal("missing variables must not start an encoder or deliver the restricted file")
				}
			}
			update := func(value string, expires time.Time) {
				source.SetProgramVariables(func(key string) bool { return key == "business:block" }, func(string) ([]byte, time.Time) { return []byte(value), expires })
			}
			var stream bytes.Buffer
			var shades []byte
			var pts int64 = -1
			take := func(shade byte) {
				t.Helper()
				unit := nextProgramVideo(t, ctx, sub)
				if unit.PTS90k <= pts || !unit.DecodableKeyframe() {
					t.Fatalf("handover needs a forward PTS and decodable initial frame: %d after %d", unit.PTS90k, pts)
				}
				pts = unit.PTS90k
				stream.Write(unit.AnnexB())
				shades = append(shades, shade)
			}
			fallback := byte(16)
			if backup != "" {
				fallback = 41
				take(fallback)
			}
			if state := source.Snapshot().VirtualProgram; !slices.Equal(state.ConditionBlocked, []int{1}) || state.AutoBackup != (backup != "") {
				t.Fatalf("wrong blocked state: %+v", state)
			}
			for _, command := range []ProgramCommand{{Action: "jump", ItemIndex: 1}, {Action: "seek", PositionMS: new(int64)}, {Action: "insert", ItemIndex: 1}, {Action: "backup", BackupFile: "red.png"}} {
				if _, err := source.Command(command); !errors.Is(err, ErrProgramCommand) {
					t.Fatalf("blocked %s: %v", command.Action, err)
				}
			}
			update("false", time.Now().Add(2*time.Second))
			take(81)
			starts := source.Starts()
			initialReplay := history.ReplayContext(ctx)
			update("false", time.Now().Add(3*time.Second))
			_ = nextProgramVideo(t, ctx, sub)
			if initialReplay.Err() != nil || len(source.Snapshot().VirtualProgram.ConditionBlocked) != 0 || starts != source.Starts() {
				t.Fatal("true TTL renewal disrupted the programme")
			}
			if _, err := source.Command(ProgramCommand{Action: "pause"}); err != nil {
				t.Fatal(err)
			}
			for {
				if state := source.Snapshot().VirtualProgram; state.Paused && !state.Pending {
					break
				}
				_ = nextProgramVideo(t, ctx, sub)
			}
			update("true", time.Now().Add(time.Second))
			if initialReplay.Err() == nil {
				t.Fatal("revoked media still available to the previous replay")
			}
			take(fallback)
			if source.Snapshot().VirtualProgram.Paused {
				t.Fatal("expired paused picture is still displayed")
			}
			if backup == "" {
				until("scheduled")
				if source.PID() != 0 || len(workers) != baseline {
					t.Fatal("standby retained the encoding slot")
				}
			}
			expires := time.Now().Add(750 * time.Millisecond)
			update("false", expires)
			take(81)
			ttlReplay := history.ReplayContext(ctx)
			select {
			case <-ttlReplay.Done():
			case <-ctx.Done():
				t.Fatal("TTL alone did not revoke history")
			}
			if time.Now().Before(expires) {
				t.Fatal("lease expired before its configured deadline")
			}
			take(fallback)
			pictures := decodeProgram(t, ff, &stream, 80, 48, len(shades))
			for i, expected := range shades {
				if delta := int(pictures[i][0]) - int(expected); delta < -2 || delta > 2 {
					t.Errorf("frame %d Y=%d wants %d", i, pictures[i][0], expected)
				}
			}
			cancel()
			waitForLiveCleanup(t, source, scratch)
		})
	}
}

func TestProgramLeaseRenewalAfterExpiryRevokesOldPreview(t *testing.T) {
	spec := config.VirtualSource{Playlist: []config.VirtualItem{{File: "gated.mp4", Condition: &config.AppearanceCondition{Key: "business:on", Operator: "exists"}}}}
	source := New(config.Source{ID: "test", VirtualSource: &spec}, 1, media.NewFanout(2), nil)
	c := source.conditions
	defer c.close()
	lookup := func(expires time.Time) func(string) ([]byte, time.Time) {
		return func(string) ([]byte, time.Time) { return []byte("1"), expires }
	}
	if _, ok := source.ProgramPreviewContext(t.Context(), 1); ok {
		t.Fatal("issued preview without matching variable")
	}
	now := time.Now()
	source.SetProgramVariables(nil, lookup(now.Add(5*time.Second)))
	first, ok := source.ProgramPreviewContext(t.Context(), 1)
	if !ok {
		t.Fatal("matched cue denied")
	}
	c.mu.Lock()
	c.timer.Stop()
	prior := new(*c.current.Load())
	prior.until[0] = now.Add(-time.Second)
	c.current.Store(prior)
	c.mu.Unlock()
	source.SetProgramVariables(nil, lookup(now.Add(10*time.Second)))
	second, ok := source.ProgramPreviewContext(t.Context(), 1)
	if !ok || first == second || first.Err() == nil || second.Err() != nil {
		t.Fatal("renewal after expiry reused an ended authorization lease")
	}
}
