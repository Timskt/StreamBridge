//go:build !lite && !liteweb && !windows

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"hash/crc32"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

const liveRestartChild = "STREAMBRIDGE_TEST_LIVE_RESTART_CONFIG"

func TestLiveDurationAcrossGatewayProcesses(t *testing.T) {
	if path := os.Getenv(liveRestartChild); path != "" {
		if err := run([]string{"run", "--web", "--config", path, "--web-port", "0", "--web-code-file", path + ".test-code"}); err != nil {
			t.Fatal(err)
		}
		return
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is required to decode the local RTSP and preview streams")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("FFprobe is required to inspect the insertion")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Second)
	t.Cleanup(cancel)
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.yaml")
	assetDir := filepath.Join(dir, "assets")
	if err := os.Mkdir(assetDir, 0700); err != nil {
		t.Fatal(err)
	}
	clip := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "color=magenta:s=320x180:r=10:d=1.2",
		"-c:v", "libx264", "-threads", "1", "-pix_fmt", "yuv420p", filepath.Join(assetDir, "notice.mp4"))
	if output, err := clip.CombinedOutput(); err != nil {
		t.Fatalf("encode local insertion: %v (%s)", err, output)
	}
	cameraToken, readerPassword := rand.Text(), rand.Text()
	camera, err := startVirtualRTSPSource("127.0.0.1:0", cameraToken)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(camera.Close)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rtspAddr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	const threshold = 8
	cfg := config.Config{
		RTSPListen: rtspAddr, LogLevel: "error",
		Sources: []config.Source{{ID: "cam", URL: "rtsp://" + virtualRTSPUsername + ":${SB_RESTART_CAMERA_TOKEN}@" + camera.Addr() + "/" + virtualRTSPPath,
			RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1,
			RTSPOutputs: []config.RTSPOutput{{Path: "/live", Username: "reader", Password: "${SB_RESTART_READER_PASSWORD}", Filter: "main"}}}},
		Filters: []config.Filter{{ID: "main", Width: 320, Height: 180, FPS: 10, BitrateKbps: 500, GOP: 10,
			Layers: []config.FilterLayer{{Type: "video", File: "notice.mp4", FullFrame: true, Appearance: &config.AppearanceRule{
				ID: "notice", Mode: "live_duration", Playback: "once", PersistHistory: true, LiveDuration: &config.AppearanceLiveDuration{AfterSeconds: threshold, Restart: "resume"},
			}}, {Type: "mask", X: 8, Y: 8, Width: 32, Height: 32}}}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	start := func() *liveRestartGateway {
		return startLiveRestartGateway(t, ctx, path, []string{
			"STREAMBRIDGE_ASSETS=" + assetDir, "SB_RESTART_CAMERA_TOKEN=" + cameraToken, "SB_RESTART_READER_PASSWORD=" + readerPassword,
		})
	}
	endpoint := "rtsp://reader:" + readerPassword + "@" + rtspAddr + "/live"
	first := start()
	first.read(ctx, t)
	initial := startLiveRestartDecoder(t, ctx, ffmpeg, endpoint)
	select {
	case _, ok := <-initial.pictures:
		if !ok {
			t.Fatalf("first receiver produced no picture: %s", initial.diagnostics(endpoint))
		}
	case <-time.After(6 * time.Second):
		t.Fatal("first receiver did not decode a picture within six seconds")
	}
	go func() {
		for range initial.pictures {
		}
	}()
	first.wait(ctx, t, "four seconds of output", func(rule app.AppearanceStatus) bool {
		return rule.LiveDuration.Runs == 0 && rule.LiveDuration.ElapsedSeconds == 4
	})
	initial.stop(t)
	first.stop(t)
	waitVirtualRTSPSessions(t, camera, 0)
	if snapshot, err := os.Stat(config.AppearanceCheckpointPaths(path)[0]); err != nil || snapshot.Mode().Perm() != 0600 {
		t.Fatal("normal shutdown did not persist a private live duration checkpoint")
	}

	// The second process is separated from the first by a real offline interval.
	time.Sleep(1200 * time.Millisecond)
	second := start()
	restored := second.read(ctx, t)
	clock := restored.LiveDuration
	if clock.ElapsedSeconds != 4 || clock.Runs != 0 || clock.Checkpoint != "ready" || clock.PauseReason != "awaiting_live_frame" || len(clock.Targets) != 0 {
		t.Fatalf("unexpected checkpoint after restarting: %+v", clock)
	}
	second.preview(ctx, t, 5*time.Second)
	clock = second.read(ctx, t).LiveDuration
	if clock.ElapsedSeconds != restored.LiveDuration.ElapsedSeconds || clock.Runs != 0 || clock.PauseReason != "awaiting_live_frame" {
		t.Fatalf("preview incorrectly advanced the restored clock: %+v", clock)
	}

	decoder := startLiveRestartDecoder(t, ctx, ffmpeg, endpoint)
	var firstFrame, lastFrame, insertedAt time.Time
	var maxGap time.Duration
	var before, inserted, after int
	motion := make(map[uint32]struct{})
	for len(motion) < 8 {
		select {
		case picture, open := <-decoder.pictures:
			if !open {
				t.Fatal("RTSP receiver ended before insertion and recovery")
			}
			if !picture.masked {
				t.Fatal("decoded frame exposed the privacy mask")
			}
			if firstFrame.IsZero() {
				firstFrame = picture.at
			} else {
				maxGap = max(maxGap, picture.at.Sub(lastFrame))
			}
			lastFrame = picture.at
			switch {
			case picture.insertion:
				if after != 0 {
					t.Fatal("insertion restarted after natural EOF")
				}
				inserted++
				if insertedAt.IsZero() {
					insertedAt = picture.at
				}
			case inserted != 0:
				after++
				motion[picture.signature] = struct{}{}
			default:
				before++
			}
		case <-ctx.Done():
			t.Fatal("timed out receiving restored RTSP programme")
		}
	}
	insertionDelay := insertedAt.Sub(firstFrame)
	if before < 20 || inserted < 8 || after < 8 || insertionDelay < 2700*time.Millisecond || insertionDelay >= 6500*time.Millisecond || maxGap > 1800*time.Millisecond {
		t.Fatalf("unexpected resumed output: frames %d/%d/%d, insertion delay %s, largest gap %s", before, inserted, after, insertionDelay, maxGap)
	}
	second.wait(ctx, t, "one completed insertion", func(rule app.AppearanceStatus) bool {
		return rule.LiveDuration.Runs == 1 && rule.Reason == "playback_ended" && rule.LiveDuration.PauseReason == "max_runs"
	})
	beforeStop := second.read(ctx, t)
	if beforeStop.History == nil || len(beforeStop.History.Events) != 2 || beforeStop.History.Events[0].Result != "live_duration" || beforeStop.History.Events[1].Result != "playback_ended" {
		t.Fatalf("expected an activation and a natural completion: %+v", beforeStop.History)
	}
	t.Logf("real restart kept 4s through downtime and 5s of preview; decoded %d camera/%d insertion/%d restored frames, insertion after %s, max gap %s", before, inserted, after, insertionDelay, maxGap)
	decoder.stop(t)
	second.stop(t)
	waitVirtualRTSPSessions(t, camera, 0)
	third := start()
	afterRestart := third.read(ctx, t)
	if completed := afterRestart.LiveDuration; completed.Runs != 1 || completed.PauseReason != "max_runs" {
		t.Fatalf("second restart lost the consumed limit: %+v", completed)
	}
	if afterRestart.History == nil || afterRestart.History.Checkpoint != "ready" || !slices.Equal(beforeStop.History.Events, afterRestart.History.Events) ||
		afterRestart.Today == beforeStop.Today && afterRestart.TodayRuns != beforeStop.TodayRuns {
		t.Fatalf("second restart changed counters or replayed an event: %+v", afterRestart.History)
	}
	third.stop(t)
}

type liveRestartGateway struct {
	cmd  *exec.Cmd
	done chan error
	url  string
	code string
}

func startLiveRestartGateway(t *testing.T, ctx context.Context, path string, env []string) *liveRestartGateway {
	t.Helper()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLiveDurationAcrossGatewayProcesses$")
	cmd.Env = append(append(os.Environ(), env...), liveRestartChild+"="+path)
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		t.Fatal("start local gateway process")
	}
	gateway := &liveRestartGateway{cmd: cmd, done: make(chan error, 1)}
	t.Cleanup(func() { gateway.stop(t) })
	address := make(chan string, 1)
	go func() {
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			if raw := lines.Text(); strings.HasPrefix(raw, "http://127.0.0.1:") {
				if _, err := strconv.ParseUint(strings.TrimPrefix(raw, "http://127.0.0.1:"), 10, 16); err == nil {
					select {
					case address <- raw:
					default:
					}
				}
			}
		}
		gateway.done <- cmd.Wait()
	}()
	select {
	case gateway.url = <-address:
	case err := <-gateway.done:
		gateway.cmd = nil
		t.Fatalf("gateway exited before serving: %v", err)
	case <-time.After(6 * time.Second):
		t.Fatal("gateway did not start")
	}
	code, err := os.ReadFile(path + ".test-code")
	if err != nil || len(code) == 0 {
		t.Fatal("read ephemeral web login")
	}
	gateway.code = strings.TrimSpace(string(code))
	return gateway
}

func (g *liveRestartGateway) stop(t *testing.T) {
	t.Helper()
	if g.cmd == nil {
		return
	}
	if err := g.cmd.Process.Signal(syscall.SIGTERM); err != nil && err != os.ErrProcessDone {
		t.Error("signal local gateway shutdown")
	}
	select {
	case err := <-g.done:
		if err != nil {
			t.Errorf("local gateway did not stop normally: %v", err)
		}
	case <-time.After(6 * time.Second):
		_ = g.cmd.Process.Kill()
		<-g.done
		t.Error("local gateway did not shut down within six seconds")
	}
	g.cmd = nil
}

func (g *liveRestartGateway) get(ctx context.Context, endpoint string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, g.url+endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+g.code)
	return http.DefaultClient.Do(req)
}

func (g *liveRestartGateway) read(ctx context.Context, t *testing.T) app.AppearanceStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for ctx.Err() == nil {
		response, err := g.get(ctx, "/api/appearance?source=cam&filter=main")
		if err == nil {
			var status struct{ Current app.DirectorStatus }
			err := json.NewDecoder(io.LimitReader(response.Body, 32<<10)).Decode(&status)
			response.Body.Close()
			if err == nil && response.StatusCode == http.StatusOK && len(status.Current.Appearances) == 1 && status.Current.Appearances[0].LiveDuration != nil {
				return status.Current.Appearances[0]
			}
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Fatal("authenticated appearance status unavailable")
	return app.AppearanceStatus{}
}

func (g *liveRestartGateway) wait(ctx context.Context, t *testing.T, label string, test func(app.AppearanceStatus) bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 14*time.Second)
	defer cancel()
	var last app.AppearanceStatus
	for ctx.Err() == nil {
		last = g.read(ctx, t)
		if test(last) {
			return
		}
		time.Sleep(80 * time.Millisecond)
	}
	t.Fatalf("waiting for %s: state %s, reason %s, progress %+v", label, last.State, last.Reason, last.LiveDuration)
}

func (g *liveRestartGateway) preview(ctx context.Context, t *testing.T, hold time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, hold+5*time.Second)
	defer cancel()
	response, err := g.get(ctx, "/api/preview?source=cam%2Fmain&format=mjpeg&quality=compact")
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatal("open authenticated MJPEG preview")
	}
	defer response.Body.Close()
	_, params, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || params["boundary"] == "" {
		t.Fatal("preview did not serve multipart JPEG")
	}
	reader := multipart.NewReader(response.Body, params["boundary"])
	until := time.Now().Add(hold)
	var frames int
	for time.Now().Before(until) {
		part, err := reader.NextPart()
		if err != nil {
			t.Fatal("MJPEG preview ended before the required interval")
		}
		image, err := jpeg.Decode(io.LimitReader(part, 2<<20))
		part.Close()
		if err != nil {
			t.Fatalf("decode preview image: %v", err)
		}
		bounds := image.Bounds()
		x, y := bounds.Dx(), bounds.Dy()
		r, g, b, _ := image.At(x/20, y/10).RGBA()
		if max(r, g, b) > 0x2222 {
			t.Fatal("privacy mask missing from preview")
		}
		frames++
	}
	if frames < 12 {
		t.Fatalf("preview only delivered %d frames", frames)
	}
}

type liveRestartPicture struct {
	at        time.Time
	signature uint32
	masked    bool
	insertion bool
}

type liveRestartDecoder struct {
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	pictures chan liveRestartPicture
	done     chan struct{}
	stderr   bytes.Buffer
}

func startLiveRestartDecoder(t *testing.T, ctx context.Context, ffmpeg, endpoint string) *liveRestartDecoder {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-nostdin", "-threads", "1", "-rtsp_transport", "tcp", "-analyzeduration", "100000", "-probesize", "4096",
		"-i", endpoint, "-map", "0:v:0", "-an", "-vsync", "0", "-threads", "1", "-pix_fmt", "rgb24", "-f", "rawvideo", "pipe:1")
	d := &liveRestartDecoder{cmd: cmd, cancel: cancel, pictures: make(chan liveRestartPicture, 16), done: make(chan struct{})}
	cmd.Stderr = &d.stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		cancel()
		t.Fatal("start local RTSP decoder")
	}
	t.Cleanup(func() { d.stop(t) })
	go func() {
		defer close(d.done)
		defer close(d.pictures)
		defer cmd.Wait()
		const width, height = 320, 180
		frame := make([]byte, width*height*3)
		pixel := func(x, y int) []byte {
			offset := (y*width + x) * 3
			return frame[offset : offset+3]
		}
		for {
			if _, err := io.ReadFull(stdout, frame); err != nil {
				return
			}
			mask := pixel(16, 16)
			magenta := true
			for _, x := range []int{60, 120, 180, 240} {
				p := pixel(x, 90)
				magenta = magenta && p[0] > 170 && p[1] < 70 && p[2] > 155
			}
			picture := liveRestartPicture{time.Now(), crc32.ChecksumIEEE(frame), max(mask[0], mask[1], mask[2]) < 32, magenta}
			select {
			case d.pictures <- picture:
			case <-ctx.Done():
				return
			}
		}
	}()
	return d
}

func (d *liveRestartDecoder) diagnostics(endpoint string) string {
	<-d.done
	return strings.ReplaceAll(d.stderr.String(), endpoint, "[loopback RTSP]")
}

func (d *liveRestartDecoder) stop(t *testing.T) {
	t.Helper()
	d.cancel()
	select {
	case <-d.done:
	case <-time.After(4 * time.Second):
		_ = d.cmd.Process.Kill()
		t.Error("local RTSP decoder did not stop")
	}
}
