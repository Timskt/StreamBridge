//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"
	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestOutputMotionDecodesOnOneRTSPRouteAndRestores(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg is required for the local pixel regression")
	}
	scratch := t.TempDir()
	t.Setenv("TMPDIR", scratch)
	t.Setenv("TMP", scratch)
	t.Setenv("TEMP", scratch)
	// A full-height green marker is always covered by the left mask. A red
	// marker sits beyond the mask. Both move in output coordinates on zoom.
	// The bottom strip uses actual motion to detect a held first picture.
	frames, video := movingFixture(t, "testsrc2=s=320x180:r=10:d=8,drawbox=x=0:y=0:w=320:h=100:color=white:t=fill,"+
		"drawbox=x=12:y=0:w=30:h=100:color=lime:t=fill,drawbox=x=104:y=0:w=18:h=100:color=red:t=fill")
	cameraURL, camera := startDirectorCamera(t, video, frames, true)
	port := loopbackPort(t)
	editor := testEditor(t)
	editor.readOnlyCode = "observer-" + randomLocalID(t)
	path := func(id string, duration int) config.OutputMotion {
		return config.OutputMotion{ID: id, Track: config.MotionTrack{Version: 1, Frames: []config.MotionFrame{
			{AtMS: 0, X: .2, Y: .2, Zoom: 2},
			{AtMS: duration, X: .23, Y: .22, Zoom: 2.3},
		}}}
	}
	cfg := config.Config{RTSPListen: fmt.Sprintf("127.0.0.1:%d", port), LogLevel: "error",
		Filters: []config.Filter{{ID: "main", Width: 320, Height: 180, FPS: 10, GOP: 10, BitrateKbps: 900,
			Layers: []config.FilterLayer{{Type: "mask", Width: 48, Height: 100}}, OutputMotions: []config.OutputMotion{path("short", 1700), path("long", 16000)}}},
		Sources: []config.Source{{ID: "cam", URL: cameraURL, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1,
			RTSPOutputs: []config.RTSPOutput{{Path: "selected", Filter: "main", Username: "reader", Password: "local-test-password"},
				{Path: "peer", Username: "reader", Password: "local-test-password"}}}},
	}
	encode := func() []byte {
		t.Helper()
		data, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	configData := encode()
	if err := os.WriteFile(editor.path, configData, 0600); err != nil {
		t.Fatal(err)
	}
	pageRevision := editor.revision(configData)
	parsed, err := config.Parse(configData)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	ready := make(chan *app.Gateway, 1)
	go func() {
		done <- app.RunWithOptions(ctx, parsed, "output-motion-test", app.Options{Serve: func(ctx context.Context, g *app.Gateway) error {
			ready <- g
			<-ctx.Done()
			return nil
		}})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("local gateway did not stop")
		}
	})
	var gateway *app.Gateway
	select {
	case gateway = <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("local gateway startup timed out")
	}
	editor.gateway = gateway
	baseCommand := app.DirectorCommand{Source: "cam", Filter: "main"}
	request := func(command app.DirectorCommand, want int, alter func(*http.Request)) app.DirectorStatus {
		t.Helper()
		command.Source, command.Filter = baseCommand.Source, baseCommand.Filter
		input := struct {
			app.DirectorCommand
			Revision string `json:"revision,omitempty"`
		}{DirectorCommand: command}
		if command.Action == "motion_start" {
			input.Revision = pageRevision
		}
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		r := localRequest(editor, "/api/director", body)
		if alter != nil {
			alter(r)
		}
		answer := httptest.NewRecorder()
		editor.ServeHTTP(answer, r)
		if answer.Code != want {
			t.Fatalf("%s HTTP %d, want %d, %s", command.Action, answer.Code, want, answer.Body.String())
		}
		var value struct {
			Current app.DirectorStatus `json:"current"`
		}
		if want == http.StatusOK {
			if err := json.Unmarshal(answer.Body.Bytes(), &value); err != nil {
				t.Fatal(err)
			}
		}
		return value.Current
	}
	start := func(id, name string, want int) app.DirectorStatus {
		t.Helper()
		return request(app.DirectorCommand{Action: "motion_start", ID: id, Output: "rtsp:selected", Scene: name}, want, nil)
	}
	status := func() app.DirectorStatus {
		return request(app.DirectorCommand{Action: "status"}, http.StatusOK, nil)
	}
	await := func(label string, check func() bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if check() {
				return
			}
			time.Sleep(40 * time.Millisecond)
		}
		t.Fatal(label)
	}
	motionCommand := app.DirectorCommand{Source: "cam", Filter: "main", Action: "motion_start", Output: "rtsp:selected", ID: "security", Scene: "long"}
	request(motionCommand, http.StatusForbidden, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+editor.readOnlyCode) })
	request(motionCommand, http.StatusForbidden, func(r *http.Request) { r.Header.Set("Origin", "http://foreign.example") })
	if _, err := gateway.DirectScene(motionCommand); !errors.Is(err, app.ErrSceneCommand) {
		t.Fatal("ordinary workflow scene dispatch accepted an output motion")
	}
	// The disk revision and resolved runtime are checked separately. An output
	// may keep its path/ordinal while acquiring a new destination or profile.
	oldRevision := pageRevision
	oldPassword := cfg.Sources[0].RTSPOutputs[0].Password
	cfg.Sources[0].RTSPOutputs[0].Password = "different-fake-password"
	unapplied := encode()
	if err := os.WriteFile(editor.path, unapplied, 0600); err != nil {
		t.Fatal(err)
	}
	start("stale-disk", "short", http.StatusConflict)
	pageRevision = editor.revision(unapplied)
	start("new-disk-old-runtime", "short", http.StatusConflict)
	if state := status(); state.Motion != nil {
		t.Fatal("stale destination request unexpectedly started motion")
	}
	cfg.Sources[0].RTSPOutputs[0].Password = oldPassword
	if err := os.WriteFile(editor.path, configData, 0600); err != nil {
		t.Fatal(err)
	}
	pageRevision = oldRevision
	selected := startMotionReader(t, port, "selected")
	peer := startMotionReader(t, port, "peer")
	await("loopback readers did not get video and G.711", func() bool { return selected.count() >= 12 && peer.count() >= 12 })
	readEncoder := func(phase string) {
		t.Helper()
		running := 0
		for _, branch := range gateway.ProcessingStatus() {
			if branch.PID == 0 {
				continue
			}
			running++
			t.Logf("%s encoder working set %.2f MiB, recent output %.1f fps", phase, branch.RSSMiB, branch.OutputFPS)
			if branch.CPUPercent != nil {
				t.Logf("%s encoder CPU %.1f%% of one logical core", phase, *branch.CPUPercent)
			}
		}
		if running != 1 {
			t.Fatalf("%s has %d encoders, want one", phase, running)
		}
	}
	readEncoder("baseline")
	baseline := selected.count()
	start("run-short", "short", http.StatusOK)
	await("output motion did not reach the RTP stream", func() bool { return status().Motion != nil && status().Motion.State == "playing" })
	start("conflict", "long", http.StatusConflict)
	await("output motion did not complete on media time", func() bool { return status().Motion == nil })
	if state := start("run-short", "short", http.StatusOK); state.Motion != nil {
		t.Fatal("retry restarted a completed motion")
	}
	start("run-short", "long", http.StatusConflict)
	await("selected output did not recover after normal completion", func() bool { return selected.count() >= baseline+25 })
	afterShort := selected.count()
	start("run-cancel", "long", http.StatusOK)
	await("cancel check did not reach moving phase", func() bool {
		return selected.count() >= afterShort+6 && status().Motion != nil && status().Motion.State == "playing"
	})
	request(app.DirectorCommand{Action: "motion_cancel", ID: "stale", Output: "rtsp:selected"}, http.StatusConflict, nil)
	request(app.DirectorCommand{Action: "motion_cancel", ID: "run-cancel", Output: "rtsp:selected"}, http.StatusOK, nil)
	if state := start("run-cancel", "long", http.StatusOK); state.Motion != nil {
		t.Fatal("retry restarted a cancelled motion")
	}
	await("selected output did not recover after explicit stop", func() bool { return selected.count() >= afterShort+16 })
	afterCancel := selected.count()
	start("run-merge", "long", http.StatusOK)
	await("motion did not emit before hot merge", func() bool {
		return selected.count() >= afterCancel+6 && status().Motion != nil && status().Motion.State == "playing"
	})
	readEncoder("motion")
	await("motion did not keep encoding", func() bool { return selected.count() >= afterCancel+19 })
	readEncoder("motion sustained")
	peerStats := peer.read(t, false)
	if files, err := filepath.Glob(filepath.Join(scratch, "streambridge-filter-*", "output-motion.cmd")); err != nil || len(files) != 1 {
		t.Fatalf("one private command file expected during playback, got %d: %v", len(files), err)
	}
	// A second filtered target and a newly added target both reuse the one
	// previously isolated rendition. New readers must see only baseline
	// pixels from the moment their paths are announced.
	cfg.Sources[0].RTSPOutputs[1].Filter = "main"
	cfg.Sources[0].RTSPOutputs = append(cfg.Sources[0].RTSPOutputs, config.RTSPOutput{Path: "new", Filter: "main", Username: "reader", Password: "local-test-password"})
	if err := gateway.Reload(encode()); err != nil {
		t.Fatal(err)
	}
	start("new-runtime-old-disk", "short", http.StatusConflict)
	merged := encode()
	if err := os.WriteFile(editor.path, merged, 0600); err != nil {
		t.Fatal(err)
	}
	pageRevision = editor.revision(merged)
	if state := status(); state.Motion != nil || len(state.Events) == 0 || state.Events[len(state.Events)-1].Result != "config_changed" {
		t.Fatalf("hot merge did not safely stop motion: %+v", state)
	}
	start("now-shared", "short", http.StatusConflict)
	joined := startMotionReader(t, port, "new")
	joinedPeer := startMotionReader(t, port, "peer")
	await("merged routes do not send frames", func() bool {
		return joined.count() >= 15 && joinedPeer.count() >= 15 && selected.count() >= afterCancel+20
	})
	videoStats := selected.read(t, true)
	newStats, joinedPeerStats := joined.read(t, true), joinedPeer.read(t, true)
	if videoStats.moving < 21 || videoStats.base < 31 || peerStats.moving != 0 || newStats.moving != 0 || joinedPeerStats.moving != 0 {
		t.Fatalf("unexpected processed phases selected %+v sibling %+v merged new %+v merged sibling %+v", videoStats, peerStats, newStats, joinedPeerStats)
	}
	if camera.plays.Load() != 1 {
		t.Fatalf("output motion or sharing reopened the RTSP source %d times", camera.plays.Load())
	}
	if videoStats.gap > 1400*time.Millisecond || videoStats.avGap > 300*time.Millisecond || videoStats.audio < 90 {
		t.Fatalf("selected output lost cadence or G.711: %+v", videoStats)
	}
	for _, reader := range []*motionReader{selected, peer, joinedPeer, joined} {
		reader.client.Close()
	}
	// The RTSP listener keeps a DESCRIBE grace before dropping the final
	// route subscription. The on-demand input then waits its idle timeout.
	if err := camera.waitForNoSessions(14 * time.Second); err != nil {
		t.Fatal(err)
	}
	await("motion branch retained an encoder after readers disconnected", func() bool {
		for _, branch := range gateway.ProcessingStatus() {
			if branch.PID != 0 || branch.State != "idle" {
				return false
			}
		}
		return true
	})
	if entries, err := filepath.Glob(filepath.Join(scratch, "streambridge-filter-*")); err != nil || len(entries) != 0 {
		t.Fatalf("motion staging remained after readers disconnected: %v", err)
	}
	t.Logf("selected %+v, sibling %+v, merged new %+v, merged sibling %+v, single upstream PLAY", videoStats, peerStats, newStats, joinedPeerStats)
}

type motionPacket struct {
	at    time.Time
	ssrc  uint32
	pts   int64
	bytes []byte
}

type motionReader struct {
	client *gortsplib.Client
	mu     sync.Mutex
	video  []motionPacket
	audio  []motionPacket
}

func startMotionReader(t *testing.T, port int, path string) *motionReader {
	t.Helper()
	u, err := base.ParseURL(fmt.Sprintf("rtsp://reader:local-test-password@127.0.0.1:%d/%s", port, path))
	if err != nil {
		t.Fatal("build loopback RTSP URL")
	}
	protocol := gortsplib.ProtocolTCP
	client := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &protocol, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	if err := client.Start(); err != nil {
		t.Fatal(sanitizeLocalRTSPError(err))
	}
	t.Cleanup(client.Close)
	desc, _, err := client.Describe(u)
	if err != nil {
		t.Fatal(sanitizeLocalRTSPError(err))
	}
	if err := client.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(sanitizeLocalRTSPError(err))
	}
	var video *format.H264
	var audio *format.G711
	if desc.FindFormat(&video) == nil || desc.FindFormat(&audio) == nil || audio.ClockRate() != 8000 || audio.ChannelCount != 1 {
		t.Fatal("loopback RTSP output did not negotiate H.264 and G.711 A-law")
	}
	decoder, err := video.CreateDecoder()
	if err != nil {
		t.Fatal(err)
	}
	reader := &motionReader{client: client}
	client.OnPacketRTPAny(func(m *description.Media, f format.Format, packet *rtp.Packet) {
		record := motionPacket{at: time.Now(), ssrc: packet.SSRC}
		pts, ok := client.PacketPTS(m, packet)
		if ok {
			record.pts = pts
		} else {
			return
		}
		if _, ok := f.(*format.H264); ok {
			unit, err := decoder.Decode(packet)
			if err != nil || len(unit) == 0 {
				return
			}
			for _, nalu := range unit {
				record.bytes = append(record.bytes, 0, 0, 0, 1)
				record.bytes = append(record.bytes, nalu...)
			}
		} else if _, ok := f.(*format.G711); ok {
			record.bytes = bytes.Clone(packet.Payload)
		} else {
			return
		}
		reader.mu.Lock()
		defer reader.mu.Unlock()
		if m.Type == description.MediaTypeVideo && len(reader.video) < 256 {
			reader.video = append(reader.video, record)
		} else if m.Type == description.MediaTypeAudio && len(reader.audio) < 1024 {
			reader.audio = append(reader.audio, record)
		}
	})
	if _, err := client.Play(nil); err != nil {
		t.Fatal(sanitizeLocalRTSPError(err))
	}
	return reader
}

func (r *motionReader) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.video)
}

type motionReadStats struct {
	frames, changed, moving, base, audio int
	gap, avGap                           time.Duration
}

func (r *motionReader) read(t *testing.T, masked bool) motionReadStats {
	t.Helper()
	r.mu.Lock()
	video, audio := append([]motionPacket(nil), r.video...), append([]motionPacket(nil), r.audio...)
	r.mu.Unlock()
	stats := motionReadStats{frames: len(video), audio: len(audio)}
	var h264 bytes.Buffer
	for i, frame := range video {
		if i > 0 {
			prev := video[i-1]
			if frame.ssrc != prev.ssrc || frame.pts <= prev.pts {
				t.Fatal("RTSP video SSRC or PTS changed unexpectedly")
			}
			stats.gap = max(stats.gap, frame.at.Sub(prev.at))
		}
		h264.Write(frame.bytes)
	}
	for i, frame := range audio {
		if i > 0 && (frame.ssrc != audio[i-1].ssrc || frame.pts <= audio[i-1].pts) {
			t.Fatal("RTSP audio SSRC or PTS changed unexpectedly")
		}
		if len(frame.bytes) != 160 || !bytes.Equal(frame.bytes, bytes.Repeat([]byte{0xd5}, 160)) {
			t.Fatal("G.711 payload changed in output motion")
		}
	}
	if len(audio) < 10 {
		t.Fatal("too few G.711 samples")
	}
	audioIndex := 0
	for _, frame := range video {
		for audioIndex+1 < len(audio) && audio[audioIndex+1].pts*90000/8000 <= frame.pts {
			audioIndex++
		}
		if audioIndex+1 < len(audio) {
			prev, next := audio[audioIndex].pts*90000/8000, audio[audioIndex+1].pts*90000/8000
			if prev <= frame.pts && frame.pts <= next {
				stats.avGap = max(stats.avGap, time.Duration(min(frame.pts-prev, next-frame.pts))*time.Second/90000)
			}
		}
	}
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-hide_banner", "-loglevel", "error", "-xerror", "-threads", "1", "-f", "h264", "-i", "pipe:0",
		"-vsync", "0", "-pix_fmt", "rgb24", "-threads", "1", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = &h264
	pixels, err := cmd.Output()
	const frameSize = 320 * 180 * 3
	if err != nil || len(pixels) != len(video)*frameSize {
		t.Fatalf("decode %d continuous RTP pictures: got %d pictures: %v", len(video), len(pixels)/frameSize, err)
	}
	var prior []byte
	for i, frame := range video {
		picture := pixels[i*frameSize : (i+1)*frameSize]
		if prior != nil && !bytes.Equal(prior, picture) {
			stats.changed++
		}
		prior = picture
		var red, green int
		for x := range 320 {
			point := picture[(30*320+x)*3:]
			if point[0] > 180 && point[1] < 70 && point[2] < 70 {
				red = max(red, x)
			}
			if point[0] < 65 && point[1] > 170 && point[2] < 65 {
				green++
			}
		}
		if masked && green > 0 {
			t.Fatalf("picture %d exposed %d protected pixels at RTP %d", i, green, frame.pts)
		}
		if !masked && green < 15 {
			t.Fatal("the independently routed camera fixture lost its original marker")
		}
		if red > 150 {
			stats.moving++
		} else if red >= 110 && red <= 123 {
			stats.base++
		} else {
			t.Fatalf("picture %d red marker at %d: expected baseline or moving projection", i, red)
		}
	}
	if stats.changed < len(video)*2/3 {
		t.Fatalf("decoded pixel updates stalled: %+v", stats)
	}
	return stats
}
