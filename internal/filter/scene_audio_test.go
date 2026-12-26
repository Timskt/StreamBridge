//go:build !lite && !liteweb

package filter

import (
	"context"
	"encoding/binary"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/g711"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func cameraTone(t *testing.T, codec media.Codec, samples int) []byte {
	t.Helper()
	pcm := make([]byte, samples*2)
	for i := 0; i < samples; i++ {
		v := int16(4200 * math.Sin(2*math.Pi*float64(i)*1000/8000))
		binary.BigEndian.PutUint16(pcm[i*2:], uint16(v))
	}
	var payload []byte
	var err error
	if codec == media.CodecG711A {
		payload, err = g711.Alaw(pcm).Marshal()
	} else {
		payload, err = g711.Mulaw(pcm).Marshal()
	}
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func toneStrength(u media.AccessUnit, hz float64) float64 {
	var pcm []byte
	if u.Codec == media.CodecG711A {
		var a g711.Alaw
		a.Unmarshal(u.Payload)
		pcm = a
	} else {
		var m g711.Mulaw
		m.Unmarshal(u.Payload)
		pcm = m
	}
	var x, y float64
	for i := range u.Payload {
		sample := float64(int16(binary.BigEndian.Uint16(pcm[2*i:])))
		phase := 2 * math.Pi * float64(i) * hz / 8000
		x += sample * math.Cos(phase)
		y += sample * math.Sin(phase)
	}
	return 2 * math.Hypot(x, y) / float64(len(u.Payload))
}

func TestSceneAudioPlayback(t *testing.T) {
	ff := ffmpeg(t)
	units := sample(t, media.CodecH264, "160x96", 46, 0, 20)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	// The visible clip lasts longer than the soundtrack. Use independent
	// tones so a returned camera packet cannot masquerade as asset audio.
	runCommand(t, exec.CommandContext(ctx, ff, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=1.2", "-f", "lavfi", "-i", "sine=frequency=400:sample_rate=48000:duration=0.7", "-vf", "hue=h=120", "-c:v", "libx264", "-threads", "1", "-preset", "ultrafast", "-c:a", "aac", "-ac", "2", "-y", filepath.Join(dir, "insert.mp4")))
	for _, tc := range []struct {
		name, mode     string
		camera         media.Codec
		mute, director bool
	}{
		{"asset-alaw", "asset", media.CodecG711A, false, false},
		{"mix-mulaw", "mix", media.CodecG711U, false, true},
		{"video-only", "asset", "", false, false},
		{"mute-layer", "mute", media.CodecG711A, false, false},
		{"camera", "camera", media.CodecG711U, false, false},
		{"restore-mute", "asset", media.CodecG711A, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			spec := config.Filter{ID: "audio", Mute: tc.mute, Layers: []config.FilterLayer{
				{Type: "video", File: "insert.mp4", FullFrame: true, Audio: tc.mode},
				{Type: "mask", X: 20, Y: 20, Width: 40, Height: 30},
			}}
			if tc.director {
				spec.Layers[0].Audio = "camera"
				spec.DirectorAudio = tc.mode
			}
			input, output := media.NewFanout(256), media.NewFanout(256)
			if tc.camera != "" {
				input.SetAudioFormat(tc.camera, 8000, 1)
			}
			reader, ok := output.SubscribeUnits(ctx)
			if !ok {
				t.Fatal("subscribe")
			}
			ps := output.Subscribe(ctx)
			done := make(chan struct{})
			go func() { defer close(done); Run(ctx, spec, input, output) }()
			waitActive(t, input, true)
			start := units[0].PTS90k
			voice := cameraTone(t, tc.camera, 200) // 25 ms; crosses FLV packet boundaries
			for i, u := range units {
				u.Received = time.Now()
				input.PublishUnit(u)
				if tc.camera != "" {
					for j := 0; j < 2; j++ {
						pts := start + int64(i*2+j)*2250
						input.PublishUnit(media.AccessUnit{Codec: tc.camera, Received: time.Now(), PTS90k: pts, DTS90k: pts, Payload: voice})
					}
				}
				time.Sleep(17 * time.Millisecond)
			}
			time.Sleep(120 * time.Millisecond)
			if len(ps.C) != len(reader.C) {
				t.Fatalf("PS and AU counts differ: %d/%d", len(ps.C), len(reader.C))
			}
			var video []media.AccessUnit
			var lastVideo, lastAudio, maxSkew, maxGap int64
			var early, late, restored int
			for len(reader.C) > 0 {
				frame := <-reader.C
				u := *frame.Unit
				frame.Release()
				if u.IsVideo() {
					if len(video) == 0 && (!u.Random || u.PTS90k != start) || len(video) > 0 && u.PTS90k-lastVideo != 4500 {
						t.Fatalf("broken video timeline after %d pictures: %d", len(video), u.PTS90k-lastVideo)
					}
					lastVideo = u.PTS90k
					video = append(video, u)
					continue
				}
				if len(video) == 0 || u.PTS90k <= lastAudio || u.PTS90k != u.DTS90k || (tc.camera != "" && u.Codec != tc.camera) || (tc.camera == "" && u.Codec != media.CodecG711A) {
					t.Fatalf("invalid audio timestamp or format at %d: %v", u.PTS90k-start, u.Codec)
				}
				if lastAudio != 0 {
					maxGap = max(maxGap, u.PTS90k-lastAudio)
				}
				lastAudio = u.PTS90k
				maxSkew = max(maxSkew, u.PTS90k-lastVideo, lastVideo-u.PTS90k)
				ms := (u.PTS90k - start) / 90
				camera, asset := toneStrength(u, 1000), toneStrength(u, 400)
				switch {
				case ms < 1200 && tc.mode == "mute":
					t.Fatalf("muted layer leaked audio at %dms", ms)
				case ms >= 100 && ms < 600:
					early++
					if (camera > 900) != (tc.mode == "mix" || tc.mode == "camera") || (asset > 700) != (tc.mode == "mix" || tc.mode == "asset") {
						t.Fatalf("wrong audio at %dms: camera=%.0f asset=%.0f", ms, camera, asset)
					}
				case ms >= 850 && ms < 1150:
					late++
					if asset > 100 || (camera > 900) != (tc.mode == "mix" || tc.mode == "camera") {
						t.Fatalf("short-track handling at %dms: camera=%.0f asset=%.0f", ms, camera, asset)
					}
				case ms >= 1200:
					restored++
					if tc.mute || tc.camera == "" || camera < 3500 || asset > 100 {
						t.Fatalf("bad restoration at %dms: camera=%.0f asset=%.0f", ms, camera, asset)
					}
				}
			}
			t.Logf("video=%d active=%d short-track=%d restored=%d max audio gap=%dms max AV skew=%dms", len(video), early, late, restored, maxGap/90, maxSkew/90)
			if len(video) < 42 || tc.mode != "mute" && (early < 18 || late < 10) || !tc.mute && tc.camera != "" && restored < 20 || maxGap > 4500 || maxSkew > 10800 {
				t.Fatal("scene audio/video continuity")
			}
			reader.Stop()
			ps.Stop()
			waitActive(t, input, false)
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("clip worker was retained")
			}
			pixels := decodePictures(t, video, 160, 96)
			size := 160 * 96 * 3 / 2
			for i := range video {
				checkPixel(t, pixels[i*size:], 160, 30, 30, 16)
			}
			if difference(pixels[4*size:5*size], pixels[14*size:15*size]) < 2 || difference(pixels[14*size:15*size], pixels[35*size:36*size]) < 15 {
				t.Fatal("clip motion or camera restoration missing")
			}
		})
	}
}

func TestSceneAudioRejectsMissingTrack(t *testing.T) {
	ff := ffmpeg(t)
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	runCommand(t, exec.CommandContext(t.Context(), ff, "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10:duration=1", "-an", "-c:v", "libx264", "-threads", "1", "-y", filepath.Join(dir, "silent.mp4")))
	layer := config.FilterLayer{Type: "video", File: "silent.mp4", FullFrame: true}
	spec := config.Filter{ID: "silent", DirectorScenes: []config.DirectorScene{{ID: "insert", Audio: "mix", Layers: []config.FilterLayer{layer}}}}
	if err := Check(spec); err == nil || !strings.Contains(err.Error(), "audio track") {
		t.Fatalf("unusable inactive scene accepted: %v", err)
	}
	spec.DirectorScenes = nil
	layer.Audio = "asset"
	spec.Layers = []config.FilterLayer{layer}
	if _, err := prepareAssets(spec, false); err == nil || !strings.Contains(err.Error(), "audio track") {
		t.Fatalf("missing staged track accepted: %v", err)
	}
}
