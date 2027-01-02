//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/virtualsource"
)

func TestAssetSourceViewerRTSP(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	root := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", root)
	t.Setenv("STREAMBRIDGE_FFMPEG", ffmpeg)
	t.Setenv("STREAMBRIDGE_FFPROBE", ffprobe)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	fixture := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x96:r=10:d=1.2",
		"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=8000:duration=0.7", "-c:v", "libx264", "-threads", "1", "-g", "12", "-bf", "0", "-c:a", "aac", filepath.Join(root, "private.mp4"))
	if out, err := fixture.CombinedOutput(); err != nil {
		t.Fatalf("generate local picture sequence: %v (%s)", err, out)
	}
	for _, tc := range []struct {
		mode  string
		codec media.Codec
		pcma  bool
	}{{"encode", media.CodecH264, true}, {"encode", media.CodecH265, true}, {"copy", media.CodecH264, false}, {"copy", media.CodecH265, true}} {
		t.Run(tc.mode+"/"+string(tc.codec), func(t *testing.T) {
			mode, pcma := tc.mode, tc.pcma
			spec := config.VirtualSource{File: "private.mp4", Clock: "viewer", VideoMode: mode, Width: 160, Height: 96, FPS: 10}
			if tc.codec == media.CodecH265 {
				if err := virtualsource.CheckHEVC(); err != nil {
					t.Skip(err)
				}
				spec.VideoCodec = "h265"
			}
			if pcma {
				spec.Audio = "g711a"
			}
			if mode == "copy" && tc.codec == media.CodecH265 {
				spec.File = "private-hevc.mkv"
				fixture := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=s=160x96:r=10:d=1.2",
					"-f", "lavfi", "-i", "sine=frequency=400:sample_rate=8000:duration=1.2", "-c:v", "libx265", "-threads", "1", "-g", "12", "-bf", "0",
					"-pix_fmt", "yuv420p", "-x265-params", "pools=none:frame-threads=1:log-level=error:repeat-headers=1:open-gop=0:scenecut=0",
					"-c:a", "pcm_alaw", "-af", "asetnsamples=n=160:p=0", filepath.Join(root, spec.File))
				if out, err := fixture.CombinedOutput(); err != nil {
					t.Fatalf("generate HEVC/G.711 picture sequence: %v (%s)", err, out)
				}
			}
			route := config.RTSPOutput{Path: "/asset", Username: "viewer", Password: "fixture-only"}
			cfg := config.Config{LogLevel: "error", RTSPListen: fmt.Sprintf("127.0.0.1:%d", freePort(t)), Sources: []config.Source{{
				ID: "local", VirtualSource: &spec, RTSPOutputs: []config.RTSPOutput{route},
			}}}
			gateway := runReloadFixture(t, cfg)
			in := gateway.inputs["local"]
			checkSharedAccess := func() {
				t.Helper()
				for _, access := range []struct {
					name string
					open func(string) (media.Subscriber, bool)
				}{{"PS preview", gateway.Preview}, {"preview reservation", gateway.ReservePreview}, {"access units", gateway.Units}} {
					for _, stream := range []string{"local", "local/draft-preview"} {
						sub, ok := access.open(stream)
						if ok {
							sub.Stop()
							t.Fatalf("independent RTSP source exposed a shared %s subscription for %q", access.name, stream)
						}
					}
				}
				if sub, err := gateway.PreviewWithFilter(ctx, "local", previewFilterSpec()); !errors.Is(err, ErrPreviewSourceUnavailable) {
					if err == nil {
						sub.Stop()
					}
					t.Fatalf("independent RTSP source admitted a shared draft filter: %v", err)
				}
				if _, err := gateway.ControlProgram(in.cfg, virtualsource.ProgramCommand{Action: "restart"}); !errors.Is(err, virtualsource.ErrProgramUnavailable) {
					t.Fatalf("independent RTSP source exposed shared playback controls: %v", err)
				}
			}
			check := func(active int, starts uint64) {
				t.Helper()
				deadline := time.Now().Add(2 * time.Second)
				for {
					s := in.virtual.Snapshot()
					p := s.VirtualProgram
					if in.source.Fanout.Active() || p.Clock != "viewer" || p.VideoMode != mode || p.EncoderPID != 0 || s.PTS90k != 0 || p.ItemIndex != 0 || p.PositionMS != 0 || p.Pending || s.Retries != 0 || mode == "encode" && p.CopyStarts != 0 || mode == "copy" && p.EncoderStarts != 0 {
						t.Fatalf("unexpected shared media or wrong mode: %+v, retries %d", p, s.Retries)
					}
					if p.Viewers == active && p.ReservedViewers == 0 && p.EncoderStarts+p.CopyStarts == starts {
						return
					}
					if time.Now().After(deadline) {
						t.Fatalf("expected %d viewers / %d starts, got %+v", active, starts, p)
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			a, one := setupAssetRTSP(t, cfg.RTSPListen, route, tc.codec, pcma)
			b, two := setupAssetRTSP(t, cfg.RTSPListen, route, tc.codec, pcma)
			check(0, 0)
			checkSharedAccess()
			one.play(t, a)
			one.wait(t, 4)
			check(1, 1)
			two.play(t, b)
			two.wait(t, 6)
			check(2, 2)
			checkSharedAccess()
			third, _ := setupAssetRTSP(t, cfg.RTSPListen, route, tc.codec, pcma)
			var status liberrors.ErrClientBadStatusCode
			if _, err := third.Play(nil); !errors.As(err, &status) || status.Code != base.StatusServiceUnavailable {
				t.Fatalf("over-budget viewer PLAY should return 503, got %v", err)
			}
			third.Close()
			check(2, 2)
			if _, err := b.Pause(); err != nil {
				t.Fatal(err)
			}
			check(1, 2)
			previousPTS := two.lastVideo
			second := two.privatePictures(t, ctx, ffmpeg, pcma)
			two.play(t, b)
			two.wait(t, 6)
			one.wait(t, 3)
			check(2, 3)
			b.Close()
			check(1, 3)
			replay := two.privatePictures(t, ctx, ffmpeg, pcma)
			if int32(two.firstVideoTS-previousPTS) <= 0 {
				t.Fatal("private PLAY moved the wire timestamp backwards after PAUSE")
			}
			// A route replacement must release the old session even if the client
			// has not sent TEARDOWN. An unchanged config must keep the clock alive.
			reloadFixture(t, gateway, cfg)
			one.wait(t, 3)
			check(1, 3)
			cfg.Sources[0].RTSPOutputs[0].Path = "/new"
			reloadFixture(t, gateway, cfg)
			check(0, 3)
			a.Close()
			first := one.privatePictures(t, ctx, ffmpeg, pcma)
			for i := range 6 {
				if !bytes.Equal(first[i], second[i]) || !bytes.Equal(first[i], replay[i]) {
					t.Fatalf("PLAY did not restart from the same image at frame %d", i)
				}
			}
		})
	}
	t.Run("stop", func(t *testing.T) {
		spec := config.VirtualSource{
			File: "private.mp4", Clock: "viewer", EndAction: "stop", DurationMS: 600,
			Width: 160, Height: 96, FPS: 10, Audio: "g711a",
		}
		route := config.RTSPOutput{Path: "/once", Username: "viewer", Password: "fixture-only"}
		cfg := config.Config{LogLevel: "error", RTSPListen: fmt.Sprintf("127.0.0.1:%d", freePort(t)), Sources: []config.Source{{
			ID: "finite", VirtualSource: &spec, RTSPOutputs: []config.RTSPOutput{route}, MaxSessions: 1,
		}}}
		in := runReloadFixture(t, cfg).inputs["finite"]
		if in.source.Fanout.ViewerDone() != nil {
			t.Fatal("the shared factory should survive an individual EOF")
		}
		var first [][]byte
		for i := range 2 {
			client, capture := playAssetRTSP(t, cfg.RTSPListen, route)
			// Do not send TEARDOWN. The server must end the interleaved TCP
			// session after the last picture, before the client's 4s timeout.
			if err := client.Wait(); err == nil || time.Since(capture.started) > 3*time.Second {
				t.Fatalf("RTSP session did not end at program EOF: %v", err)
			}
			if capture.frames != 6 || capture.audio != 30 {
				t.Fatalf("expected the entire 600 ms clip, got %d pictures and %d PCMA packets", capture.frames, capture.audio)
			}
			state := in.virtual.Snapshot()
			p := state.VirtualProgram
			if p.Viewers != 0 || p.ReservedViewers != 0 || p.EncoderStarts != uint64(i+1) || state.Retries != 0 {
				t.Fatalf("private EOF retained a slot or restarted playback: %+v", p)
			}
			pictures := capture.privatePictures(t, ctx, ffmpeg, true)
			if i == 0 {
				first = pictures
				continue
			}
			for frame := range 6 {
				if !bytes.Equal(first[frame], pictures[frame]) {
					t.Fatalf("replay changed picture %d after EOF", frame)
				}
			}
		}
	})
}

// The client has paused or stopped. Keep its packet identity across a new
// PLAY, resetting only the per-playout picture and cadence observations.
func (c *assetRTSPCapture) privatePictures(t *testing.T, ctx context.Context, ffmpeg string, pcma bool) [][]byte {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	elapsed := c.firstPicture.Sub(c.started)
	if c.err != nil || c.frames < 6 || elapsed > 2*time.Second || elapsed <= 0 || c.maxGap > 400*time.Millisecond {
		t.Fatalf("private RTSP play: %d frames, first %s, gap %s, error %v", c.frames, elapsed, c.maxGap, c.err)
	}
	if pcma && c.audio < (c.frames-1)*5-2 || !pcma && c.audio != 0 {
		t.Fatalf("unexpected PCMA count %d for %d pictures", c.audio, c.frames)
	}
	hashes := c.decode(t, ctx, ffmpeg, "160x96")
	for i := 1; i < len(hashes); i++ {
		if bytes.Equal(hashes[i], hashes[i-1]) {
			t.Fatalf("private RTSP froze at frame %d", i)
		}
	}
	t.Logf("private RTSP decoded %d changing pictures, %d PCMA packets, PLAY to first picture %s, max interval %s", c.frames, c.audio, elapsed, c.maxGap)
	c.frames, c.audio, c.maxGap = 0, 0, 0
	c.video.Reset()
	return hashes
}
