//go:build !lite && !liteweb

package virtualsource

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/bluenviron/mediacommon/v2/pkg/formats/mpegts"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func TestLiveProgramMixesFileAndCameraThenReturnsLive(t *testing.T) {
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec), func(t *testing.T) {
			ff, directory, scratch := liveTestEnvironment(t, true)
			units := cameraFixture(t, ff, codec, "testsrc2=", 10, 5)
			liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=red:s=80x48", "-frames:v", "1", "-threads", "1", filepath.Join(directory, "intro.png"))
			gain := 50
			source, output, _ := startLiveTestSource(t, config.VirtualSource{
				Playlist: []config.VirtualItem{
					{File: "intro.png", DurationMS: 400},
					{Source: "cam", Filter: "privacy", DurationMS: 800, VolumePct: &gain},
					{File: "intro.png", DurationMS: 400},
				},
				EndAction: "source", EndSource: "cam", EndFilter: "privacy",
				Width: 80, Height: 48, FPS: 10, BitrateKbps: 160, Audio: "g711a",
			})
			camera := media.NewFanout(48)
			camera.SetAudioFormat(media.CodecG711U, 8000, 1)
			source.SetInputs(map[string]*media.Fanout{"cam/privacy": camera})
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			defer sendCamera(ctx, camera, units, 10, media.CodecG711U)()
			sub, ok := output.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe")
			}
			defer sub.Stop()
			var raw bytes.Buffer
			var pictures []media.AccessUnit
			var sound [][]byte
			var gap time.Duration
			for len(pictures) < 26 || len(sound) < 127 {
				frame := nextLiveFrame(t, ctx, sub)
				u := *frame.Unit
				frame.Release()
				if u.IsAudio() {
					if u.Codec != media.CodecG711A || len(u.Payload) != 160 || u.PTS90k != int64(len(sound))*1800 {
						t.Fatalf("invalid output audio at packet %d: %s, length=%d, pts=%d", len(sound), u.Codec, len(u.Payload), u.PTS90k)
					}
					sound = append(sound, u.Payload)
					continue
				}
				i := len(pictures)
				if u.Placeholder || u.DTS90k != int64(i)*9000 || u.PTS90k != u.DTS90k || u.Discontinuity != (i == 0) {
					t.Fatalf("wrong sample at frame %d: pts=%d dts=%d discontinuity=%t slate=%t, status=%+v", i, u.PTS90k, u.DTS90k, u.Discontinuity, u.Placeholder, source.Snapshot().VirtualProgram)
				}
				switch i {
				case 0, 4, 12, 16:
					if !u.DecodableKeyframe() {
						t.Fatalf("no complete IDR at switch %d", i)
					}
				}
				if i > 0 {
					gap = max(gap, u.Received.Sub(pictures[i-1].Received))
				}
				pictures = append(pictures, u)
				raw.Write(u.AnnexB())
			}
			state := source.Snapshot().VirtualProgram
			if state.LiveSource != "cam" || state.AutoBackup || state.PositionMS != 1600 || source.Starts() != 4 {
				t.Fatalf("ending live source not active: %+v", state)
			}
			if _, err := source.Command(ProgramCommand{Action: "pause"}); err != ErrProgramUnavailable {
				t.Fatalf("pause a live source: %v", err)
			}
			luma := decodeProgram(t, ff, &raw, 80, 48, len(pictures))
			intro, program, ending := pixelDistance(luma[0], luma[12]), pixelDistance(luma[5], luma[10]), pixelDistance(luma[16], luma[24])
			if intro > 1 || program < 1 || ending < 1 {
				t.Fatalf("file, live interval or ending live source displayed incorrect content: %v %v %v", intro, program, ending)
			}
			var reduced, full int
			first := liveAudioTableValue(t, 50, 0xd4)
			second := liveAudioTableValue(t, 100, 0xd4)
			for i, packet := range sound {
				if i < 20 || i >= 60 && i < 80 {
					if packet[0] != 0xd5 || !allBytesEqual(packet) {
						t.Fatalf("camera audio leaked into still image at packet %d", i)
					}
				} else if i < 60 {
					reduced += bytes.Count(packet, []byte{first})
				} else {
					full += bytes.Count(packet, []byte{second})
				}
			}
			if reduced < 30*160 || full < 37*160 {
				t.Fatalf("camera tone missing or wrong gain: %d reduced, %d full samples", reduced, full)
			}
			sub.Stop()
			waitForLiveCleanup(t, source, scratch)
			if camera.Active() || len(workers) != 0 {
				t.Fatal("camera subscription or channel slot survived departure")
			}
			t.Logf("%s → H.264, %d decoded pictures and %d PCMA packets, longest video gap %v", codec, len(pictures), len(sound), gap)
		})
	}
}

// A running filter with a fixed GOP cannot force a new IDR on subscription.
// Join immediately after one IDR and wait for the next at the normal cadence.
func TestLiveProgramHandoffBetweenKeyframes(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	units := cameraFixture(t, ff, media.CodecH264, "testsrc2=", 10, 5, "drawbox=x=0:y=0:w=48:h=48:c=black:t=fill")
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=red:s=160x96", "-frames:v", "1", "-threads", "1", filepath.Join(directory, "intro.png"))
	source, output, _ := startLiveTestSource(t, config.VirtualSource{
		Playlist:  []config.VirtualItem{{File: "intro.png", DurationMS: 300}, {Source: "cam", Filter: "protected", DurationMS: 2000}},
		EndAction: "stop", Width: 160, Height: 96, FPS: 10, BitrateKbps: 300, Audio: "g711a",
	})
	feed, raw := media.NewFanout(32), media.NewFanout(32)
	source.SetInputs(map[string]*media.Fanout{"cam/protected": feed, "cam": raw})
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	select {
	case <-feed.Changes():
	case <-ctx.Done():
		t.Fatal("live item did not subscribe")
	}
	started := time.Now()
	// The first four packets are predictive. The earlier IDR was published
	// before this subscription existed, just as in the two-window console.
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for n := 1; ; n++ {
			select {
			case <-ctx.Done():
				return
			case at := <-tick.C:
				u := units[n%len(units)]
				u.DTS90k, u.PTS90k, u.Received = int64(n)*9000, int64(n)*9000, at
				if err := feed.PublishUnit(u); err != nil {
					t.Errorf("publish frame %d: %v", n, err)
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-done }()
	var stream bytes.Buffer
	var audio, video int
	var first time.Duration
	for video < 10 {
		frame := nextLiveFrame(t, ctx, sub)
		u := *frame.Unit
		frame.Release()
		if u.Placeholder || raw.Active() {
			t.Fatalf("unexpected slate or raw subscription at video %d after %v", video, u.Received.Sub(started))
		}
		if u.IsAudio() {
			if u.PTS90k != int64(audio)*1800 || len(u.Payload) != 160 || !allBytesEqual(u.Payload) || u.Payload[0] != 0xd5 {
				t.Fatalf("G.711 continuity at packet %d", audio)
			}
			audio++
			continue
		}
		if u.PTS90k != int64(video)*9000 || u.DTS90k != u.PTS90k || u.Discontinuity != (video == 0) {
			t.Fatalf("discontinuity at frame %d: %d/%d", video, u.PTS90k, u.DTS90k)
		}
		if video == 3 {
			first = u.Received.Sub(started)
			if !u.DecodableKeyframe() || first < 450*time.Millisecond || first > 1500*time.Millisecond {
				t.Fatalf("expected first available IDR, got keyframe=%t after %v", u.DecodableKeyframe(), first)
			}
		}
		stream.Write(u.AnnexB())
		video++
	}
	luma := decodeProgram(t, ff, &stream, 160, 96, video)
	if !allBytesEqual(luma[0]) || luma[0][0] < 70 || pixelDistance(luma[3], luma[9]) < 1 || source.Starts() != 2 {
		t.Fatalf("wrong intro, frozen camera or extra encoder starts: %d", source.Starts())
	}
	for i, frame := range luma[3:] {
		if frame[16*160+16] > 26 {
			t.Fatalf("camera mask missing at frame %d", i)
		}
	}
	sub.Stop()
	waitForLiveCleanup(t, source, scratch)
	if feed.Active() || raw.Active() {
		t.Fatal("camera subscription leaked after handoff")
	}
	t.Logf("%d decoded frames, %d PCMA packets, late IDR after %v, two encoder starts", video, audio, first)
}

func TestLiveProgramHandoffStandbyDeadline(t *testing.T) {
	for _, check := range []struct {
		name string
		want time.Duration
	}{
		{"ongoing", 650 * time.Millisecond}, // last progress at 300 ms, then one idle window
		{"silent", 350 * time.Millisecond},
		{"audio only", 350 * time.Millisecond},
		{"duplicate video", 350 * time.Millisecond},
		{"discontinuity", 350 * time.Millisecond},
		{"placeholder", 350 * time.Millisecond},
		{"limited file", 350 * time.Millisecond},
		{"limited live", 350 * time.Millisecond},
		{"backup configured", 350 * time.Millisecond},
		{"cold start", 350 * time.Millisecond},
	} {
		t.Run(check.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				out, feed := media.NewFanout(4), media.NewFanout(4)
				s := New(config.Source{VirtualSource: &config.VirtualSource{FPS: 10}}, 1, out, nil)
				s.plainFileOnAir = check.name != "limited file"
				if check.name == "backup configured" {
					s.spec.BackupFile = "backup.png"
				}
				part := encodingPart{continuation: check.name != "cold start"}
				if check.name == "limited live" {
					part.item.Condition = &config.AppearanceCondition{Key: "web:active"}
				}
				key := media.AccessUnit{Codec: media.CodecH264, Random: true, NALUs: [][]byte{{0x67, 1}, {0x68, 1}, {0x65, 1}}}
				l := liveProgram{source: s, part: part, slate: []media.AccessUnit{key}, total: 1}
				sub, _ := feed.SubscribeUnits(t.Context())
				defer sub.Stop()
				done := make(chan error, 1)
				started := time.Now()
				go func() {
					_, err := l.awaitPicture(t.Context(), sub)
					done <- err
				}()
				for n := 1; n <= 6; n++ {
					time.Sleep(100 * time.Millisecond)
					if check.name == "silent" {
						continue
					}
					u := media.AccessUnit{Codec: media.CodecH264, DTS90k: int64(n) * 9000, Received: time.Now(), NALUs: [][]byte{{0x41, 1}}}
					switch check.name {
					case "audio only":
						u = media.AccessUnit{Codec: media.CodecG711A, Payload: []byte{0xd5}}
					case "duplicate video":
						u.DTS90k = 0
					case "discontinuity":
						u.Discontinuity = n == 3
					case "placeholder":
						u.Placeholder = n == 3
					}
					if err := feed.PublishUnit(u); err != nil {
						t.Fatal(err)
					}
				}
				if err := <-done; err != errLiveItemComplete {
					t.Fatal(err)
				}
				if got := s.lastFrame.Load().Sub(started); got != check.want {
					t.Fatalf("slate at %v, want %v", got, check.want)
				}
			})
		})
	}
}

func TestLiveProgramFlushAndReplacementKeepExactPrivacyInput(t *testing.T) {
	checkProgramPrivacyInput(t, "h264", "h264")
}

func TestHEVCProgramFlushAndReplacementKeepExactPrivacyInput(t *testing.T) {
	if err := CheckHEVC(); err != nil {
		t.Skip(err)
	}
	checkProgramPrivacyInput(t, "h265", "hevc")
}

func checkProgramPrivacyInput(t *testing.T, codec, format string) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	protected := cameraFixture(t, ff, media.CodecH264, "testsrc2=", 25, 10)
	replacement := cameraFixture(t, ff, media.CodecH265, "testsrc2=", 25, 10)
	input, raw, later := media.NewFanout(64), media.NewFanout(64), media.NewFanout(64)
	for _, feed := range []*media.Fanout{input, raw, later} {
		feed.SetAudioFormat(media.CodecG711U, 8000, 1)
	}
	liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", "color=c=blue:s=80x48", "-frames:v", "1", "-threads", "1", filepath.Join(directory, "safe.png"))
	source, output, _ := startLiveTestSource(t, config.VirtualSource{
		Playlist:  []config.VirtualItem{{Source: "cam", Filter: "privacy", DurationMS: 20_000}},
		EndAction: "stop", BackupFile: "safe.png", Width: 80, Height: 48, FPS: 13, BitrateKbps: 180, Audio: "g711a", VideoCodec: codec,
	})
	source.SetInputs(map[string]*media.Fanout{"cam/privacy": input, "cam": raw})
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	defer sendCamera(ctx, raw, protected, 25, media.CodecG711U)()
	send := sendCamera(ctx, input, protected, 25, media.CodecG711U)
	defer send()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var framePTS, audioEnd int64 = -1, -1
	video := func() (media.PSFrame, media.AccessUnit) {
		t.Helper()
		for {
			frame := nextLiveFrame(t, ctx, sub)
			u := *frame.Unit
			frame.Release()
			if sub.Superseded(frame) {
				continue
			}
			if u.IsAudio() {
				if u.Codec != media.CodecG711A || len(u.Payload) != 160 || u.PTS90k < audioEnd || u.Placeholder && (!allBytesEqual(u.Payload) || u.Payload[0] != 0xd5) {
					t.Fatalf("invalid audio at %d after %d or live tone during backup", u.PTS90k, audioEnd)
				}
				audioEnd = u.PTS90k + 1800
				continue
			}
			if u.PTS90k <= framePTS || u.DTS90k != u.PTS90k || u.PTS90k < audioEnd-1800 || raw.Active() {
				t.Fatalf("video/audio time moved backward: video=%d→%d, audio ends=%d, raw=%v", framePTS, u.PTS90k, audioEnd, raw.Active())
			}
			framePTS = u.PTS90k
			return frame, u
		}
	}
	segment := func(count int, placeholder bool) media.PSFrame {
		t.Helper()
		var annexB bytes.Buffer
		var first media.PSFrame
		for i := range count {
			frame, unit := video()
			if unit.Placeholder != placeholder {
				t.Fatalf("unexpected rendition of frame %d at %d: placeholder=%t", i, unit.PTS90k, unit.Placeholder)
			}
			if i == 0 {
				if !unit.DecodableKeyframe() {
					t.Fatal("rendition boundary lacks an IDR with parameter sets")
				}
				first = frame
			}
			annexB.Write(unit.AnnexB())
		}
		pictures := decodeProgramCodec(t, ff, &annexB, 80, 48, count, format)
		if placeholder {
			for _, luma := range pictures {
				if luma[0] < 39 || luma[0] > 43 || !allBytesEqual(luma) {
					t.Fatal("backup output is not solid blue")
				}
			}
		} else if pixelDistance(pictures[0], pictures[count-1]) < 1 {
			t.Fatal("resumed live output did not change")
		}
		return first
	}
	held := segment(5, false)
	pid := source.PID()
	if pid == 0 {
		t.Fatal("live encoder did not start")
	}
	send()
	input.Flush()
	if !sub.Superseded(held) {
		t.Fatal("previously dequeued frame is still valid after upstream flush")
	}
	segment(4, true)
	defer sendCamera(ctx, input, protected, 25, media.CodecG711U)()
	// One packet already emitted by the safe loop may still be queued as
	// the new encoder warms. Capture the first complete live segment.
	for {
		_, u := video()
		if !u.Placeholder {
			if !u.DecodableKeyframe() || source.PID() == 0 || source.PID() == pid {
				t.Fatal("original camera did not resume with a replacement encoder and a complete keyframe")
			}
			break
		}
	}
	oldGeneration := output.Generation()
	source.SetInputs(map[string]*media.Fanout{"cam": raw})
	if output.Generation() == oldGeneration {
		t.Fatal("replaced privacy input did not invalidate the output")
	}
	segment(5, true)
	if input.Active() || raw.Active() || source.PID() != 0 || source.Snapshot().VirtualProgram.LiveSource != "" {
		t.Fatal("missing privacy rendition retained a subscription, process or live status")
	}
	source.SetInputs(map[string]*media.Fanout{"cam/privacy": later, "cam": raw})
	defer sendCamera(ctx, later, replacement, 25, media.CodecG711U)()
	var stream bytes.Buffer
	var got int
	for got < 6 {
		_, u := video()
		if u.Placeholder && got == 0 {
			continue
		}
		if u.Placeholder || got == 0 && !u.DecodableKeyframe() {
			t.Fatal("replacement rendition did not start cleanly")
		}
		stream.Write(u.AnnexB())
		got++
	}
	pictures := decodeProgramCodec(t, ff, &stream, 80, 48, got, format)
	if pixelDistance(pictures[0], pictures[got-1]) < 1 || input.Active() || raw.Active() || !later.Active() {
		t.Fatal("replacement rendition did not advance or retained the previous subscription")
	}
	sub.Stop()
	waitForLiveCleanup(t, source, scratch)
	if later.Active() || len(workers) != 0 {
		t.Fatal("replacement input or playback slot survived departure")
	}
	t.Log("13 fps H.264/H.265 and fallback pixels, PCMA timestamps, stale frames, and old processes and subscriptions verified")
}

func TestLiveProgramAvailabilityReleasesExpiredInput(t *testing.T) {
	ff, _, scratch := liveTestEnvironment(t, false)
	camera := media.NewFanout(32)
	units := cameraFixture(t, ff, media.CodecH264, "testsrc2=", 25, 10)
	deadline := time.Now().Add(960 * time.Millisecond)
	source, output, stop := startLiveTestSource(t, config.VirtualSource{
		Playlist:  []config.VirtualItem{{Source: "cam", Filter: "mask", DurationMS: 10_000, ValidUntil: deadline.Format(time.RFC3339Nano)}},
		EndAction: "stop", Width: 80, Height: 48, FPS: 13, BitrateKbps: 180,
	})
	source.SetInputs(map[string]*media.Fanout{"cam/mask": camera})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	defer sendCamera(ctx, camera, units, 25, "")()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var live, cleared int
	var previous int64 = -1
	var stream bytes.Buffer
	for cleared == 0 {
		frame := nextLiveFrame(t, ctx, sub)
		u := *frame.Unit
		frame.Release()
		if u.PTS90k <= previous {
			t.Fatal("expiry moved the channel clock backward")
		}
		previous = u.PTS90k
		if !u.Received.Before(deadline) {
			if !u.DecodableKeyframe() {
				t.Fatal("expiry did not overwrite the previous picture")
			}
			cleared++
		} else {
			live++
		}
		stream.Write(u.AnnexB())
	}
	waitForProgramEnd(t, source)
	if live < 5 || camera.Active() || source.PID() != 0 || len(workers) != 0 {
		t.Fatalf("expired live source retained resources: live=%d, state=%+v", live, source.Snapshot())
	}
	pictures := decodeProgram(t, ff, &stream, 80, 48, live+cleared)
	black := pictures[len(pictures)-1]
	if !allBytesEqual(black) || black[0] != 16 || pixelDistance(pictures[0], pictures[live-1]) < 1 {
		t.Fatal("expired source was not replaced with a new, fully black frame")
	}
	stop()
	waitForLiveCleanup(t, source, scratch)
	t.Logf("13 fps: decoded %d moving live frames, then a black IDR with the encoder and input released", live)
}

func TestLiveProgramEndSourceSurvivesLostAssetDirectory(t *testing.T) {
	ff, directory, scratch := liveTestEnvironment(t, true)
	if err := os.Remove(directory); err != nil {
		t.Fatal(err)
	}
	units := cameraFixture(t, ff, media.CodecH264, "testsrc2=", 10, 5)
	camera := media.NewFanout(32)
	source, output, _ := startLiveTestSource(t, config.VirtualSource{
		File: "mount-lost.mp4", EndAction: "source", EndSource: "cam", EndFilter: "mask",
		Width: 80, Height: 48, FPS: 10, BitrateKbps: 180,
	})
	source.SetInputs(map[string]*media.Fanout{"cam/mask": camera})
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	defer sendCamera(ctx, camera, units, 10, "")()
	sub, ok := output.SubscribeUnits(ctx)
	if !ok {
		t.Fatal("subscribe")
	}
	defer sub.Stop()
	var stream bytes.Buffer
	for i := range 10 {
		u := nextProgramVideo(t, ctx, sub)
		if u.Placeholder || i == 0 && !u.DecodableKeyframe() || u.PTS90k != int64(i)*9000 {
			t.Fatal("lost asset directory prevented the configured camera from providing a usable picture")
		}
		stream.Write(u.AnnexB())
	}
	pictures := decodeProgram(t, ff, &stream, 80, 48, 10)
	if pixelDistance(pictures[0], pictures[4]) < 1 || source.Snapshot().VirtualProgram.LiveSource != "cam" {
		t.Fatal("the configured ending camera was not active")
	}
	sub.Stop()
	waitForLiveCleanup(t, source, scratch)
	if camera.Active() {
		t.Fatal("ending camera subscription survived departure")
	}
}

func TestLiveProgramPreservesBFrameDisplayOrderAcrossGOP(t *testing.T) {
	ff, _, scratch := liveTestEnvironment(t, false)
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec), func(t *testing.T) {
			const fps, count = 25, 34
			units := reorderedCameraFixture(t, ff, codec)
			camera := media.NewFanout(48)
			source, output, _ := startLiveTestSource(t, config.VirtualSource{
				Playlist:  []config.VirtualItem{{Source: "cam", DurationMS: 2400}},
				EndAction: "stop", Width: 80, Height: 48, FPS: fps, BitrateKbps: 500,
			})
			source.SetInputs(map[string]*media.Fanout{"cam": camera})
			ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
			defer cancel()
			defer sendCamera(ctx, camera, units, fps, "")()
			sub, ok := output.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe")
			}
			defer sub.Stop()
			var stream bytes.Buffer
			var largestGap time.Duration
			var previous time.Time
			for i := range count {
				u := nextProgramVideo(t, ctx, sub)
				if u.Placeholder || i == 0 && !u.DecodableKeyframe() || u.DTS90k != u.PTS90k || u.PTS90k != int64(i)*90000/fps {
					t.Fatalf("output %d: time=%d/%d placeholder=%v random=%v", i, u.PTS90k, u.DTS90k, u.Placeholder, u.Random)
				}
				if i > 0 {
					largestGap = max(largestGap, u.Received.Sub(previous))
				}
				previous = u.Received
				stream.Write(u.AnnexB())
			}
			pictures := decodeProgram(t, ff, &stream, 80, 48, count)
			for i, luma := range pictures {
				if got, want := float64(luma[len(luma)/2]), float64(20+3*i); math.Abs(got-want) > 1 {
					t.Fatalf("display-order frame %d has luma %.0f, want %.0f", i, got, want)
				}
			}
			sub.Stop()
			waitForLiveCleanup(t, source, scratch)
			if camera.Active() {
				t.Fatal("camera subscription retained after leaving")
			}
			t.Logf("%d decoded H.264 pictures in presentation order across a source GOP boundary, longest frame interval %v", count, largestGap)
		})
	}
}

func reorderedCameraFixture(t *testing.T, ff string, codec media.Codec) []media.AccessUnit {
	t.Helper()
	encoder, params := "libx264", "-x264-params"
	settings := "scenecut=0:keyint=25:min-keyint=25:b-adapt=0:open-gop=0"
	if codec == media.CodecH265 {
		if encoders := liveCommand(t, ff, nil, "-hide_banner", "-encoders"); !bytes.Contains(encoders, []byte(" libx265 ")) {
			t.Skip("FFmpeg libx265 unavailable")
		}
		encoder, params = "libx265", "-x265-params"
		settings += ":repeat-headers=1:pools=none:frame-threads=1:log-level=error"
	}
	data := liveCommand(t, ff, nil, "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", "nullsrc=s=80x48:r=25,geq=lum=20+3*N:cb=128:cr=128",
		"-threads", "1", "-c:v", encoder, "-pix_fmt", "yuv420p", "-crf", "10", "-bf", "2", params, settings, "-frames:v", "50", "-an", "-f", "mpegts", "pipe:1")
	reader := mpegts.Reader{R: bytes.NewReader(data)}
	if err := reader.Initialize(); err != nil {
		t.Fatal(err)
	}
	reader.OnDecodeError(func(err error) { t.Fatal(err) })
	var units []media.AccessUnit
	var reordered int
	add := func(pts, dts int64, nals [][]byte) error {
		random := h264.IsRandomAccess(nals)
		if codec == media.CodecH265 {
			random = h265.IsRandomAccess(nals)
		}
		if len(units) > 0 {
			prior := units[len(units)-1]
			if dts-prior.DTS90k != 3600 {
				t.Fatal("test source DTS does not follow transmission cadence")
			}
			if pts < prior.PTS90k {
				reordered++
			}
		}
		units = append(units, media.AccessUnit{Codec: codec, PTS90k: pts, DTS90k: dts, NALUs: nals, Random: random})
		return nil
	}
	if codec == media.CodecH264 {
		reader.OnDataH264(reader.Tracks()[0], add)
	} else {
		reader.OnDataH265(reader.Tracks()[0], add)
	}
	for err := reader.Read(); err != io.EOF; err = reader.Read() {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(units) != 50 || reordered < 10 || !units[0].DecodableKeyframe() || !units[25].DecodableKeyframe() {
		t.Fatalf("invalid B-frame fixture: %d units and %d reordered timestamps", len(units), reordered)
	}
	return units
}

func liveAudioTableValue(t *testing.T, gain int, input byte) byte {
	t.Helper()
	table, err := liveAudioTable(media.CodecG711U, media.CodecG711A, gain)
	if err != nil {
		t.Fatal(err)
	}
	return table[input]
}

func cameraFixture(t *testing.T, ff string, codec media.Codec, source string, fps, gop int, filters ...string) []media.AccessUnit {
	t.Helper()
	encoder, format, codecParams := "libx264", "h264", "-x264-params"
	settings := fmt.Sprintf("aud=1:repeat-headers=1:scenecut=0:keyint=%d:min-keyint=%d", gop, gop)
	if codec == media.CodecH265 {
		if encoders := liveCommand(t, ff, nil, "-hide_banner", "-encoders"); !bytes.Contains(encoders, []byte(" libx265 ")) {
			t.Skip("FFmpeg libx265 unavailable")
		}
		encoder, format, codecParams = "libx265", "hevc", "-x265-params"
		settings += ":pools=none:frame-threads=1:log-level=error:open-gop=0"
	}
	// Use an integral number of GOPs below the Annex B parser's NAL limit.
	frames := min(fps/gop, 2) * gop
	input := fmt.Sprintf("%ssize=160x96:rate=%d", source, fps)
	for _, filter := range filters {
		input += "," + filter
	}
	raw := liveCommand(t, ff, nil, "-v", "error", "-f", "lavfi", "-i", input, "-threads", "1", "-c:v", encoder,
		"-preset", "ultrafast", "-tune", "zerolatency", "-pix_fmt", "yuv420p", "-bf", "0", codecParams, settings, "-frames:v", fmt.Sprint(frames), "-an", "-f", format, "pipe:1")
	var nals h264.AnnexB
	if err := nals.Unmarshal(raw); err != nil {
		t.Fatal(err)
	}
	result := make([]media.AccessUnit, 0, frames)
	for _, nal := range nals {
		var delimiter, random bool
		if codec == media.CodecH264 {
			typ := h264.NALUType(nal[0] & 31)
			delimiter, random = typ == h264.NALUTypeAccessUnitDelimiter, typ == h264.NALUTypeIDR
		} else {
			typ := h265.NALUType(nal[0] >> 1 & 63)
			delimiter, random = typ == h265.NALUType_AUD_NUT, typ == h265.NALUType_IDR_W_RADL || typ == h265.NALUType_IDR_N_LP
		}
		if delimiter || len(result) == 0 {
			result = append(result, media.AccessUnit{Codec: codec})
		}
		u := &result[len(result)-1]
		u.NALUs = append(u.NALUs, nal)
		u.Random = u.Random || random
	}
	if len(result) != frames || !result[0].DecodableKeyframe() {
		t.Fatalf("got %d source pictures or missing initial parameter sets", len(result))
	}
	return result
}

// Send a fake camera at its real picture/sample cadence. Each new source
// generation responds to the keyframe request at the next video tick.
func sendCamera(parent context.Context, camera *media.Fanout, units []media.AccessUnit, fps int, audio media.Codec) func() {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTicker(20 * time.Millisecond)
		defer timer.Stop()
		var n, position int
		var epoch uint64
		const origin = 1 << 34
		sound := bytes.Repeat([]byte{0xd4}, 160)
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-timer.C:
				pts := origin + int64(n)*1800
				if n%(50/fps) == 0 {
					if key := camera.KeyframeEpoch(); epoch != key {
						position, epoch = 0, key
					}
					u := units[position]
					u.PTS90k, u.DTS90k, u.Received = pts+u.PTS90k-u.DTS90k, pts, now
					_ = camera.PublishUnit(u)
					position = (position + 1) % len(units)
				}
				if audio != "" {
					_ = camera.PublishUnit(media.AccessUnit{Codec: audio, PTS90k: pts, DTS90k: pts, Received: now, Payload: sound})
				}
				n++
			}
		}
	}()
	return func() { cancel(); <-done }
}
