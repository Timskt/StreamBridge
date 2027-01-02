package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/pion/rtp"
	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

// TestDirectorBrowserAgainstLiveGateway runs only when STREAMBRIDGE_DIRECTOR_BROWSER=1.
// It starts the real app and editor, a loopback H.264 RTSP camera, an authenticated
// RTSP rendition reader, and Chromium. No external network or stored credentials
// are used by this test.
func TestDirectorBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_DIRECTOR_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_DIRECTOR_BROWSER=1 to run the real-browser integration")
	}
	if app.Lite {
		t.Skip("scene director requires the standard edition")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("Node.js is required for the opt-in browser integration")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg is required to generate and decode the local test stream")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is required by the configured filter capability check")
	}

	assetDir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", assetDir)
	if err := os.WriteFile(filepath.Join(assetDir, "temperature.json"), []byte(`{"value":null}`), 0600); err != nil {
		t.Fatal("start local temperature overlay asset")
	}
	frames, videoFormat := directorH264Fixture(t)
	cameraURL, camera := startDirectorCamera(t, videoFormat, frames)
	webPort := loopbackPort(t)
	rtspPort := loopbackPort(t)
	insertRTSP := fmt.Sprintf("rtsp://reader:local-test-password@127.0.0.1:%d/insert", rtspPort)
	code := "sbw-" + randomLocalID(t)
	web, err := ListenWithCode(filepath.Join(t.TempDir(), "gateway.yaml"), webPort, code)
	if err != nil {
		t.Fatal("start local editor")
	}

	viewer := rand.Text()
	if err := web.ConfigureAccounts(fmt.Sprintf(`[{"id":"mobile","role":"viewer","code":%q,"streams":["cam/main"]}]`, viewer)); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		RTSPListen: fmt.Sprintf("127.0.0.1:%d", rtspPort),
		LogLevel:   "error",
		Filters: []config.Filter{{
			ID: "main", Width: 320, Height: 180, FPS: 10, BitrateKbps: 500, GOP: 10,
			Layers: []config.FilterLayer{{Type: "mask", X: 8, Y: 8, Width: 40, Height: 40}},
			DirectorScenes: []config.DirectorScene{
				{ID: "guard", Name: "值守场景", Audio: "camera", Priority: 10, Layers: []config.FilterLayer{{Type: "box", X: 100, Y: 70, Width: 90, Height: 60, Size: 10, Color: "#00ff00"}}},
				{ID: "alert", Name: "告警场景", Audio: "camera", Priority: 20, Layers: []config.FilterLayer{{Type: "box", X: 210, Y: 70, Width: 80, Height: 60, Size: 10, Color: "#ff0000"}}},
				{ID: "wide", Name: "巡航全景", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 320, Height: 180}, {Type: "box", X: 100, Y: 70, Width: 90, Height: 60, Size: 10, Color: "#00ff00"}}},
				{ID: "detail", Name: "巡航细节", Audio: "camera", Layers: []config.FilterLayer{{Type: "crop", Width: 160, Height: 90}, {Type: "box", X: 50, Y: 35, Width: 45, Height: 30, Size: 5, Color: "#ff0000"}}},
			},
		}, {
			ID: "clip", Width: 320, Height: 180, FPS: 10, BitrateKbps: 500, GOP: 10,
			DirectorScenes: []config.DirectorScene{{ID: "insert", Name: "插播测试", Audio: "camera", Layers: []config.FilterLayer{
				{Type: "box", X: 110, Y: 70, Width: 90, Height: 60, Size: 10, Color: "#00ffff"},
				{Type: "box", X: 10, Y: 130, Width: 200, Height: 42, Size: 35, Color: "#201020"},
				{Type: "text", X: 18, Y: 136, Size: 24, Color: "#80ff80", File: "temperature.json", Data: &config.OverlayData{Field: "value", Variable: "business:temperature.display"}},
				{Type: "mask", X: 8, Y: 8, Width: 40, Height: 40},
			}}},
		}},
		Sources: []config.Source{{
			ID: "cam", URL: cameraURL, RTSPTransport: "tcp", OnDemand: true,
			RTSPOutputs: []config.RTSPOutput{
				{Path: "live", Username: "reader", Password: "local-test-password", Filter: "main"},
				{Path: "insert", Username: "reader", Password: "local-test-password", Filter: "clip"},
				{Path: "sibling", Username: "reader", Password: "local-test-password", Filter: "clip"},
			},
		}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal("encode local test configuration")
	}
	parsed, err := config.Parse(raw)
	if err != nil {
		t.Fatalf("parse local test configuration: %v", err)
	}
	cfg = *parsed
	if err := cfg.Validate(); err != nil {
		t.Fatalf("validate local test configuration: %v", err)
	}
	if err := os.WriteFile(web.path, raw, 0600); err != nil {
		t.Fatal("write local test configuration")
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	serveReady := make(chan struct{})
	appDone := make(chan error, 1)
	var appFinished atomic.Bool
	var activePreviewHandlers atomic.Int32
	var interruptPreview atomic.Pointer[context.CancelFunc]
	var probe directorRTSPProbe
	defer probe.close()
	go func() {
		appDone <- app.RunWithOptions(ctx, &cfg, "director-browser-test", app.Options{Serve: func(ctx context.Context, gateway *app.Gateway) error {
			web.gateway = gateway
			web.snapshot = gateway.Monitor.Current
			server := &http.Server{
				BaseContext: func(net.Listener) context.Context { return ctx },
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/__director_test/rtsp" {
						if r.Header.Get("Authorization") != "Bearer "+code {
							w.WriteHeader(http.StatusUnauthorized)
							return
						}
						if err := probe.request(r.Method, r.URL.Query().Get("action"), insertRTSP); err != nil {
							http.Error(w, sanitizeLocalRTSPError(err).Error(), http.StatusConflict)
							return
						}
						w.WriteHeader(http.StatusNoContent)
						return
					}
					if r.URL.Path == "/__director_test/preview" {
						if r.Header.Get("Authorization") != "Bearer "+code {
							w.WriteHeader(http.StatusUnauthorized)
							return
						}
						if r.Method == http.MethodPost {
							stop := interruptPreview.Load()
							if stop == nil {
								w.WriteHeader(http.StatusConflict)
								return
							}
							(*stop)()
						}
						fmt.Fprint(w, activePreviewHandlers.Load())
						return
					}
					if r.URL.Path == "/api/preview" && r.Method == http.MethodGet {
						// Retire only this decoder while leaving its TCP connection
						// intact so Chromium receives the final multipart boundary.
						previewCtx, stop := context.WithCancel(r.Context())
						defer stop()
						interruptPreview.Store(&stop)
						defer interruptPreview.CompareAndSwap(&stop, nil)
						r = r.WithContext(previewCtx)
						activePreviewHandlers.Add(1)
						defer activePreviewHandlers.Add(-1)
					}
					web.ServeHTTP(w, r)
				}),
				ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 8 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 8192,
			}
			serveDone := make(chan error, 1)
			go func() { serveDone <- server.Serve(web.listener) }()
			close(serveReady)
			select {
			case err := <-serveDone:
				if errors.Is(err, http.ErrServerClosed) {
					return nil
				}
				return err
			case <-ctx.Done():
				shutdown, stop := context.WithTimeout(context.Background(), 3*time.Second)
				defer stop()
				if err := server.Shutdown(shutdown); err != nil {
					return errors.Join(err, web.Close())
				}
				if err := <-serveDone; !errors.Is(err, http.ErrServerClosed) {
					return err
				}
				return nil
			}
		}})
	}()
	select {
	case <-serveReady:
	case err := <-appDone:
		appFinished.Store(true)
		t.Fatalf("start local gateway: %v", err)
	case <-time.After(6 * time.Second):
		t.Fatal("local gateway did not start within 6 seconds")
	}
	t.Cleanup(func() {
		cancel()
		if appFinished.Load() {
			return
		}
		select {
		case err := <-appDone:
			appFinished.Store(true)
			if err != nil {
				t.Errorf("local gateway shutdown failed: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("local gateway did not release workers within 6 seconds")
		}
	})

	reader, samples := startDirectorRenditionReader(t, rtspPort)
	readerClosed := atomic.Bool{}
	t.Cleanup(func() {
		readerClosed.Store(true)
		reader.Close()
	})
	if err := waitForChangingRendition(samples, 4*time.Second); err != nil {
		t.Fatalf("configured filtered RTSP output did not sustain changing frames: %v", err)
	}
	if plays := camera.plays.Load(); plays != 1 {
		t.Fatalf("filtered RTSP output opened %d camera sessions before the browser, want one", plays)
	}
	monitor := watchDirectorRendition(samples)
	t.Cleanup(monitor.close)
	monitorStart := monitor.snapshot().frames

	baseURL := web.Address()
	processCtx, processCancel := context.WithTimeout(t.Context(), 135*time.Second)
	defer processCancel()
	command := exec.CommandContext(processCtx, "node", filepath.Join("..", "..", "scripts", "director-live-smoke.cjs"))
	command.Env = append(os.Environ(),
		"STREAMBRIDGE_LIVE_URL="+baseURL,
		"STREAMBRIDGE_LIVE_CODE="+code,
		"STREAMBRIDGE_VIEWER_CODE="+viewer,
		"STREAMBRIDGE_TEST_INSERT_RTSP="+insertRTSP,
		"STREAMBRIDGE_TEST_BROWSER="+firstNonEmpty(os.Getenv("STREAMBRIDGE_TEST_BROWSER"), os.Getenv("BROWSER")),
	)
	output, err := command.CombinedOutput()
	message := strings.ReplaceAll(string(output), code, "[redacted local test code]")
	message = strings.ReplaceAll(message, viewer, "[redacted]")
	if err != nil {
		t.Fatalf("real-browser scene director check failed: %v\n%s", err, message)
	}
	t.Log(strings.TrimSpace(message))

	if readerClosed.Load() {
		t.Fatal("RTSP output reader closed before the browser scenario completed")
	}
	if err := monitor.waitForFrames(monitorStart+12, 4, 3*time.Second); err != nil {
		t.Fatalf("configured filtered RTSP output stopped after browser edits: %v", err)
	}
	mediaResult := monitor.snapshot()
	if mediaResult.maxGap > 2*time.Second {
		t.Fatalf("filtered RTSP output stalled for %s during browser editing", mediaResult.maxGap.Round(time.Millisecond))
	}
	t.Logf("filtered RTSP continuity during browser actions: %d decoded access units, %d distinct payloads, maximum gap %s", mediaResult.frames-monitorStart, mediaResult.unique, mediaResult.maxGap.Round(time.Millisecond))
	if plays := camera.plays.Load(); plays != 1 {
		t.Fatalf("browser preview caused a duplicate camera pull: got %d RTSP PLAYs, want one", plays)
	}
	reader.Close()
	readerClosed.Store(true)
	cancel()
	select {
	case err := <-appDone:
		appFinished.Store(true)
		if err != nil {
			t.Fatalf("gateway shutdown: %v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("gateway shutdown timed out after closing the preview and output reader")
	}
	if err := camera.waitForNoSessions(2 * time.Second); err != nil {
		t.Fatal("local fake camera session was not released after gateway shutdown")
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func loopbackPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal("allocate loopback port")
	}
	port := listener.Addr().(*net.TCPAddr).Port
	if err := listener.Close(); err != nil {
		t.Fatal("release loopback port")
	}
	return port
}

func randomLocalID(t *testing.T) string {
	t.Helper()
	var value [12]byte
	if _, err := rand.Read(value[:]); err != nil {
		t.Fatal("prepare local test identifier")
	}
	return hex.EncodeToString(value[:])
}

func directorH264Fixture(t *testing.T) ([][][]byte, *format.H264) {
	t.Helper()
	return movingFixture(t, "testsrc2=size=320x180:rate=10:duration=8")
}

func movingFixture(t *testing.T, source string) ([][][]byte, *format.H264) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "moving-testsrc.h264")
	command := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", source, "-an", "-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-x264-params", "aud=1:repeat-headers=1:keyint=10:min-keyint=10:scenecut=0", "-f", "h264", "-y", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Skipf("FFmpeg cannot generate the local H.264 fixture: %v (%s)", err, strings.TrimSpace(string(output)))
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("read generated local video fixture")
	}
	nalus := splitAnnexBNALUs(raw)
	var units [][][]byte
	var current [][]byte
	for _, nalu := range nalus {
		if len(nalu) == 0 {
			continue
		}
		if nalu[0]&31 == 9 && len(current) > 0 {
			units = append(units, current)
			current = nil
		}
		if nalu[0]&31 == 7 || nalu[0]&31 == 8 || nalu[0]&31 == 1 || nalu[0]&31 == 5 {
			current = append(current, bytes.Clone(nalu))
		}
	}
	if len(current) > 0 {
		units = append(units, current)
	}
	var sps, pps []byte
	for _, unit := range units {
		for _, nalu := range unit {
			switch nalu[0] & 31 {
			case 7:
				sps = nalu
			case 8:
				pps = nalu
			}
		}
	}
	if len(units) < 40 || len(sps) == 0 || len(pps) == 0 {
		t.Fatalf("generated H.264 fixture is incomplete, access units=%d", len(units))
	}
	return units, &format.H264{PayloadTyp: 96, PacketizationMode: 1, SPS: bytes.Clone(sps), PPS: bytes.Clone(pps)}
}

func splitAnnexBNALUs(data []byte) [][]byte {
	var starts []int
	var prefixes []int
	for i := 0; i+3 <= len(data); {
		if i+4 <= len(data) && bytes.Equal(data[i:i+4], []byte{0, 0, 0, 1}) {
			starts, prefixes = append(starts, i), append(prefixes, 4)
			i += 4
			continue
		}
		if bytes.Equal(data[i:i+3], []byte{0, 0, 1}) {
			starts, prefixes = append(starts, i), append(prefixes, 3)
			i += 3
			continue
		}
		i++
	}
	var result [][]byte
	for i, start := range starts {
		end := len(data)
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		begin := start + prefixes[i]
		for end > begin && data[end-1] == 0 {
			end--
		}
		if end > begin {
			result = append(result, data[begin:end])
		}
	}
	return result
}

type directorCamera struct {
	server  *gortsplib.Server
	stream  *gortsplib.ServerStream
	video   *description.Media
	audio   *description.Media
	format  *format.H264
	units   [][][]byte
	plays   atomic.Int32
	mu      sync.Mutex
	writers map[*gortsplib.ServerSession]chan struct{}
}

func (c *directorCamera) OnDescribe(*gortsplib.ServerHandlerOnDescribeCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *directorCamera) OnSetup(*gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	return &base.Response{StatusCode: base.StatusOK}, c.stream, nil
}

func (c *directorCamera) OnPlay(ctx *gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	c.plays.Add(1)
	stop := make(chan struct{})
	c.mu.Lock()
	c.writers[ctx.Session] = stop
	c.mu.Unlock()
	go c.writeFrames(ctx.Session, stop)
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (c *directorCamera) OnSessionClose(ctx *gortsplib.ServerHandlerOnSessionCloseCtx) {
	c.mu.Lock()
	stop := c.writers[ctx.Session]
	delete(c.writers, ctx.Session)
	if stop != nil {
		close(stop)
	}
	c.mu.Unlock()
}

func (c *directorCamera) writeFrames(session *gortsplib.ServerSession, stop <-chan struct{}) {
	encoder, err := c.format.CreateEncoder()
	if err != nil {
		return
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	var frame uint32
	var audioSequence uint16
	for {
		for _, unit := range c.units {
			select {
			case <-stop:
				return
			case <-ticker.C:
			}
			packets, err := encoder.Encode(unit)
			if err != nil {
				return
			}
			timestamp := frame * 9000
			frame++
			for _, packet := range packets {
				packet.Timestamp = timestamp
				if err := session.WritePacketRTP(c.video, packet); err != nil {
					return
				}
			}
			if c.audio != nil {
				for n := uint32(0); n < 5; n++ {
					packet := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 8, SequenceNumber: audioSequence,
						Timestamp: (frame-1)*800 + n*160, SSRC: 42}, Payload: bytes.Repeat([]byte{0xd5}, 160)}
					audioSequence++
					if err := session.WritePacketRTP(c.audio, packet); err != nil {
						return
					}
				}
			}
		}
	}
}

func startDirectorCamera(t *testing.T, videoFormat *format.H264, units [][][]byte, withAudio ...bool) (string, *directorCamera) {
	t.Helper()
	video := &description.Media{Type: description.MediaTypeVideo, Formats: []format.Format{videoFormat}}
	camera := &directorCamera{video: video, format: videoFormat, units: units, writers: make(map[*gortsplib.ServerSession]chan struct{})}
	camera.server = &gortsplib.Server{RTSPAddress: "127.0.0.1:0", Handler: camera}
	if err := camera.server.Start(); err != nil {
		t.Fatal("start loopback fake camera")
	}
	medias := []*description.Media{video}
	if len(withAudio) > 0 && withAudio[0] {
		camera.audio = &description.Media{Type: description.MediaTypeAudio, Formats: []format.Format{
			&format.G711{PayloadTyp: 8, SampleRate: 8000, ChannelCount: 1}}}
		medias = append(medias, camera.audio)
	}
	camera.stream = &gortsplib.ServerStream{Server: camera.server, Desc: &description.Session{Medias: medias}}
	if err := camera.stream.Initialize(); err != nil {
		camera.server.Close()
		t.Fatal("initialize loopback fake camera")
	}
	t.Cleanup(func() {
		camera.stream.Close()
		camera.server.Close()
	})
	port := camera.server.NetListener().Addr().(*net.TCPAddr).Port
	return fmt.Sprintf("rtsp://127.0.0.1:%d/live", port), camera
}

func (c *directorCamera) waitForNoSessions(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		active := len(c.writers)
		c.mu.Unlock()
		if active == 0 {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("camera still has active RTSP writers")
}

type directorFrameSample struct {
	at   time.Time
	ts   uint32
	hash [32]byte
}

// Describe and SETUP may warm an encoder but do not create a playback reader.
type directorRTSPProbe struct {
	mu     sync.Mutex
	client *gortsplib.Client
}

func (p *directorRTSPProbe) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client != nil {
		p.client.Close()
		p.client = nil
	}
}

func (p *directorRTSPProbe) request(method, action, endpoint string) error {
	if method != http.MethodPost {
		return errors.New("RTSP test probe requires POST")
	}
	if action == "close" {
		p.close()
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if action != "setup" || p.client != nil {
		return errors.New("invalid RTSP test probe action")
	}
	u, err := base.ParseURL(endpoint)
	if err != nil {
		return errors.New("invalid loopback probe URL")
	}
	protocol := gortsplib.ProtocolTCP
	client := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host, Protocol: &protocol, ReadTimeout: 4 * time.Second, WriteTimeout: 4 * time.Second}
	if err := client.Start(); err != nil {
		return err
	}
	desc, _, err := client.Describe(u)
	if err == nil {
		err = client.SetupAll(desc.BaseURL, desc.Medias)
	}
	if err != nil {
		client.Close()
		return err
	}
	p.client = client
	return nil
}

type directorRenditionMonitor struct {
	mu        sync.Mutex
	stop      chan struct{}
	closeOnce sync.Once
	frames    atomic.Int64
	maxGap    atomic.Int64
	unique    map[[32]byte]struct{}
}

type directorRenditionSnapshot struct {
	frames int64
	unique int
	maxGap time.Duration
}

func watchDirectorRendition(samples <-chan directorFrameSample) *directorRenditionMonitor {
	monitor := &directorRenditionMonitor{stop: make(chan struct{}), unique: make(map[[32]byte]struct{})}
	go func() {
		var previous time.Time
		for {
			select {
			case sample := <-samples:
				if !previous.IsZero() {
					gap := sample.at.Sub(previous)
					if gap > 0 {
						for {
							prior := monitor.maxGap.Load()
							if int64(gap) <= prior || monitor.maxGap.CompareAndSwap(prior, int64(gap)) {
								break
							}
						}
					}
				}
				previous = sample.at
				monitor.frames.Add(1)
				monitor.mu.Lock()
				monitor.unique[sample.hash] = struct{}{}
				monitor.mu.Unlock()
			case <-monitor.stop:
				return
			}
		}
	}()
	return monitor
}

func (m *directorRenditionMonitor) snapshot() directorRenditionSnapshot {
	m.mu.Lock()
	unique := len(m.unique)
	m.mu.Unlock()
	return directorRenditionSnapshot{frames: m.frames.Load(), unique: unique, maxGap: time.Duration(m.maxGap.Load())}
}

func (m *directorRenditionMonitor) waitForFrames(frames int64, unique int, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		current := m.snapshot()
		if current.frames >= frames && current.unique >= unique {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	current := m.snapshot()
	return fmt.Errorf("observed %d frames and %d distinct payloads", current.frames, current.unique)
}

func (m *directorRenditionMonitor) close() { m.closeOnce.Do(func() { close(m.stop) }) }

func startDirectorRenditionReader(t *testing.T, port int) (*gortsplib.Client, <-chan directorFrameSample) {
	t.Helper()
	return readDirectorRendition(t, port, nil)
}

func readDirectorRendition(t *testing.T, port int, capture *bytes.Buffer) (*gortsplib.Client, <-chan directorFrameSample) {
	t.Helper()
	protocol := gortsplib.ProtocolTCP
	client := &gortsplib.Client{Scheme: "rtsp", Host: fmt.Sprintf("127.0.0.1:%d", port), Protocol: &protocol, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	if err := client.Start(); err != nil {
		t.Fatal("start loopback RTSP rendition reader")
	}
	baseURL, err := base.ParseURL(fmt.Sprintf("rtsp://reader:local-test-password@127.0.0.1:%d/live", port))
	if err != nil {
		client.Close()
		t.Fatal("parse local rendition URL")
	}
	desc, _, err := client.Describe(baseURL)
	if err != nil {
		client.Close()
		t.Fatalf("describe local RTSP rendition: %v", sanitizeLocalRTSPError(err))
	}
	if err := client.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		client.Close()
		t.Fatalf("setup local RTSP rendition: %v", sanitizeLocalRTSPError(err))
	}
	videoFormat, ok := desc.Medias[0].Formats[0].(*format.H264)
	if !ok {
		client.Close()
		t.Fatalf("filtered RTSP output advertised %T, want H.264", desc.Medias[0].Formats[0])
	}
	decoder, err := videoFormat.CreateDecoder()
	if err != nil {
		client.Close()
		t.Fatal("create local H.264 RTP decoder")
	}
	samples := make(chan directorFrameSample, 256)
	client.OnPacketRTPAny(func(_ *description.Media, _ format.Format, packet *rtp.Packet) {
		nalus, err := decoder.Decode(packet)
		if errors.Is(err, rtph264.ErrMorePacketsNeeded) {
			return
		}
		if err != nil || len(nalus) == 0 {
			return
		}
		hash := sha256.New()
		for _, nalu := range nalus {
			if capture != nil && capture.Len()+len(nalu)+4 <= 4<<20 {
				capture.Write([]byte{0, 0, 0, 1})
				capture.Write(nalu)
			}
			_, _ = hash.Write(nalu)
		}
		var sum [32]byte
		copy(sum[:], hash.Sum(nil))
		select {
		case samples <- directorFrameSample{at: time.Now(), ts: packet.Timestamp, hash: sum}:
		default:
		}
	})
	if _, err := client.Play(nil); err != nil {
		client.Close()
		t.Fatalf("play local RTSP rendition: %v", sanitizeLocalRTSPError(err))
	}
	return client, samples
}

func waitForChangingRendition(samples <-chan directorFrameSample, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	var previous directorFrameSample
	unique := make(map[[32]byte]struct{})
	count := 0
	for count < 12 || len(unique) < 5 {
		select {
		case sample := <-samples:
			if count > 0 && time.Since(previous.at) > 700*time.Millisecond {
				return fmt.Errorf("decoded access-unit gap reached %s", time.Since(previous.at).Round(time.Millisecond))
			}
			if count > 0 && int32(sample.ts-previous.ts) <= 0 {
				return errors.New("RTP timestamp did not advance on decoded output")
			}
			unique[sample.hash] = struct{}{}
			count++
			previous = sample
		case <-deadline.C:
			return fmt.Errorf("decoded %d access units with %d distinct payloads", count, len(unique))
		}
	}
	return nil
}

func sanitizeLocalRTSPError(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(strings.ReplaceAll(err.Error(), "local-test-password", "[redacted]"))
}
