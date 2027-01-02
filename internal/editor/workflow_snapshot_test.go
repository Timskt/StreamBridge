package editor

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image/jpeg"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
)

func TestWorkflowSnapshotFixedGrant(t *testing.T) {
	if app.Lite {
		t.Skip("screenshot workflow requires Standard")
	}
	node := automation.GraphNode{ID: "capture", Action: workflowSnapshotAction}
	for _, payload := range []string{"", `{}`, `null`, `{"Source":"cam"}`, `{"source":"cam","source":"other"}`, `{"source":"rtsp://host/live"}`,
		`{"source":"cam/mask","file":"image.jpg"}`, `{"source":"cam#detail/mask"}`, `{"source":"${CAMERA}"}`} {
		node.Payload = json.RawMessage(payload)
		if validateWorkflowDeclaration(node) == nil || compileWorkflowPermissions([]automation.GraphNode{node}).fixed {
			t.Fatalf("accepted dynamic or noncanonical screenshot payload %s", payload)
		}
	}
	node.Payload, node.ValuePath = json.RawMessage(`{"source":"cam/mask"}`), "/stream"
	if validateWorkflowDeclaration(node) == nil || compileWorkflowPermissions([]automation.GraphNode{node}).fixed {
		t.Fatal("accepted destination mapping")
	}
	node.ValuePath = ""
	for _, stream := range []string{"cam", "cam/mask", "cam#detail"} {
		node.Payload = json.RawMessage(fmt.Sprintf(`{"source":%q}`, stream))
		if err := validateWorkflowDeclaration(node); err != nil {
			t.Fatal(err)
		}
		required := compileWorkflowPermissions([]automation.GraphNode{node})
		if required.permits(&monitorAccount{Streams: []string{stream}}) || required.permits(&monitorAccount{Snapshots: []string{"other"}}) ||
			!required.permits(&monitorAccount{Snapshots: []string{stream}}) {
			t.Fatalf("did not enforce exact screenshot grant for %s", stream)
		}
	}
	graph := workflowGraphDefinition{Nodes: []automation.GraphNode{node}}
	if graph.permitsMQTT(mqttclient.WorkflowMessage{}) || !graph.permitsMQTT(mqttclient.WorkflowMessage{AccountID: "automation"}) {
		t.Fatal("MQTT screenshot needs a named, granted integration account")
	}
	for _, account := range []monitorAccount{{Role: "integration", Snapshots: []string{"cam"}},
		{Role: "integration", Workflows: []string{"workflow"}, Snapshots: []string{"cam/*"}},
		{Role: "viewer", Streams: []string{"cam"}, Snapshots: []string{"cam"}}} {
		if account.validPermissions() {
			t.Fatalf("accepted invalid screenshot role or grant: %s", account.Role)
		}
	}
}

func TestWorkflowSnapshotReceiptBoundsAndDecoderBudget(t *testing.T) {
	var store workflowSnapshotStore
	defer store.close()
	first := store.add([]byte{1, 2, 3})
	for range workflowSnapshotCount {
		if store.add([]byte{7}) == "" {
			t.Fatal("store failed to allocate receipt")
		}
	}
	if store.get(first, time.Now()) != nil {
		t.Fatal("entry count did not expire oldest receipt")
	}
	large := make([]byte, maxPreviewJPEGBytes)
	first = store.add(large)
	store.add(large)
	large[0] = 99
	third := store.add(large)
	if store.get(first, time.Now()) != nil || store.bytes != workflowSnapshotBytes {
		t.Fatal("cache exceeded maximum JPEG bytes")
	}
	large[0] = 1
	if stored := store.get(third, time.Now()); stored[0] != 99 || len(stored) != cap(stored) {
		t.Fatal("store kept decoder-owned backing buffer")
	}
	if store.get(third, time.Now().Add(workflowSnapshotTTL)) != nil {
		t.Fatal("expired screenshot was retrievable")
	}
	store.close()
	if store.add([]byte{1}) != "" || store.bytes != 0 || store.timer != nil {
		t.Fatal("cache or expiry timer survived shutdown")
	}

	var slots previewSlots
	slots.live = map[*liveDecoder]struct{}{new(liveDecoder): {}}
	release, ok := slots.acquireSnapshot()
	if !ok {
		t.Fatal("one live preview prevented a screenshot")
	}
	if _, ok := slots.acquireSnapshot(); ok {
		t.Fatal("parallel snapshot accepted")
	}
	release()
	slots.live[new(liveDecoder)] = struct{}{}
	if _, ok := slots.acquireSnapshot(); ok {
		t.Fatal("screenshot bypassed busy preview limit")
	}
	slots.live = nil
	release, ok = slots.acquire("")
	if !ok {
		t.Fatal("could not reserve history decoder")
	}
	if _, ok := slots.acquireSnapshot(); ok {
		t.Fatal("screenshot bypassed busy history decoder")
	}
	release()
}

func TestWorkflowSnapshotFakeRTSP(t *testing.T) {
	s, camera, _ := workflowSnapshotGateway(t)
	revision := uint64(0)
	node := automation.GraphNode{ID: "capture", Action: workflowSnapshotAction, Payload: json.RawMessage(`{"source":"cam/mask"}`)}
	graph := &workflowGraphDefinition{ID: "capture", Entry: "capture", ReplayTTLSeconds: 60, Nodes: []automation.GraphNode{node}}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: graph}, 200)
	checkSimulation := func(response *httptest.ResponseRecorder, plays int32) {
		t.Helper()
		if text := response.Body.String(); !strings.Contains(text, `"side_effects":false`) || strings.Contains(text, `"receipt"`) || camera.plays.Load() != plays {
			t.Fatalf("dry run opened media or produced a receipt: %s", text)
		}
	}
	checkSimulation(graphCommand(t, s, workflowGraphCommand{Operation: "simulate", Graph: graph}, 200), 0)
	checkSimulation(graphCommand(t, s, workflowGraphCommand{Operation: "debug", Step: &node}, 200), 0)

	call := func(path, code string, data []byte, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := localRequest(s, path, data)
		if code == "" {
			r.Header.Del("Authorization")
		} else {
			r.Header.Set("Authorization", "Bearer "+code)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s returned %d instead of %d", r.URL.Path, w.Code, status)
		}
		return w
	}
	viewer, wrong, granted := s.accounts[0].Code, s.accounts[1].Code, s.accounts[2].Code
	event := []byte(`{"event_id":"integration","node_id":"graph.capture","payload":{"source":"cam"}}`)
	call("/api/workflow/input", viewer, event, 403)
	call("/api/workflow/input", wrong, event, 403)
	if err := s.mqttWorkflowInput(t.Context(), mqttclient.WorkflowMessage{ID: "mqtt-denied", GraphID: "capture", AccountID: "wrong", Payload: []byte("{}")}); err == nil {
		t.Fatal("MQTT raw source grant also permitted filtered source")
	}
	if camera.plays.Load() != 0 {
		t.Fatal("denied trigger started media")
	}

	busy, ok := s.previewSlots.acquire("")
	if !ok {
		t.Fatal("could not reserve fake concurrent decoder")
	}
	trigger := workflowGraphCommand{Operation: "trigger", ID: "capture", EventID: "busy"}
	response := graphCommand(t, s, trigger, 422)
	busy()
	if !strings.Contains(response.Body.String(), errWorkflowSnapshotBusy.Error()) || camera.plays.Load() != 0 {
		t.Fatal("busy screenshot did not report a bounded failure")
	}

	// The integration receives acceptance. Only editors can fetch evidence.
	accepted := call("/api/workflow/input", granted, event, 200)
	if strings.Contains(accepted.Body.String(), "receipt") {
		t.Fatal("integration ingress disclosed receipt")
	}
	trigger.EventID = "editor"
	response = graphCommand(t, s, trigger, 200)
	var run struct {
		Execution automation.WorkflowExecution
	}
	if err := json.Unmarshal(response.Body.Bytes(), &run); err != nil || len(run.Execution.Trace) != 1 || len(run.Execution.Trace[0].Receipt) != 32 {
		t.Fatalf("missing screenshot receipt: %s", response.Body.String())
	}
	path := workflowSnapshotPath + "?receipt=" + run.Execution.Trace[0].Receipt
	call(path, "", nil, 401)
	call(path, viewer, nil, 403)
	call(path, granted, nil, 403)
	call(path+"&receipt=other", s.Code(), nil, 400)
	image := call(path, s.Code(), nil, 200)
	if image.Header().Get("Content-Type") != "image/jpeg" || image.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected receipt media headers")
	}
	checkWorkflowSnapshotPixels(t, image.Body.Bytes())
	if err := camera.waitForNoSessions(4 * time.Second); err != nil {
		t.Fatal(err)
	}
	if s.previewSlots.snapshot().Active != 0 {
		t.Fatal("decoder process still tracked after capture")
	}
	plays := camera.plays.Load()
	revision = 1
	replay := workflowGraphCommand{Operation: "replay", ID: "capture", Revision: &revision, EventID: trigger.EventID}
	checkSimulation(graphCommand(t, s, replay, 200), plays)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if id, err := s.captureWorkflowSnapshot(ctx, "cam/mask"); err != errWorkflowSnapshotTimeout || id != "" || camera.plays.Load() != plays {
		t.Fatal("cancelled screenshot started media")
	}
	if err := s.mqttWorkflowInput(t.Context(), mqttclient.WorkflowMessage{ID: "mqtt-ok", GraphID: "capture", AccountID: "granted", Payload: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkflowSnapshotBrowser(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_WORKFLOW_SNAPSHOT_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_WORKFLOW_SNAPSHOT_BROWSER=1 to run browser integration")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("local Node.js required")
	}
	s, camera, url := workflowSnapshotGateway(t)
	out := os.Getenv("STREAMBRIDGE_TEST_ARTIFACTS")
	if out == "" {
		out = t.TempDir()
	} else if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/workflow-snapshot-smoke.cjs")
	cmd.Env = append(os.Environ(), "STREAMBRIDGE_TEST_SNAPSHOT_URL="+url,
		"STREAMBRIDGE_TEST_SNAPSHOT_CODE="+s.Code(), "STREAMBRIDGE_TEST_SNAPSHOT_OUT="+out)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("screenshot browser smoke: %v\n%s", err, strings.ReplaceAll(string(output), s.Code(), "[redacted]"))
	}
	for _, width := range []int{1366, 390} {
		image, err := os.ReadFile(filepath.Join(out, fmt.Sprintf("capture-%d.jpg", width)))
		if err != nil {
			t.Fatal(err)
		}
		checkWorkflowSnapshotPixels(t, image)
	}
	if err := camera.waitForNoSessions(4 * time.Second); err != nil {
		t.Fatal(err)
	}
	if s.previewSlots.snapshot().Active != 0 {
		t.Fatal("decoder process still tracked after browser capture")
	}
}

func checkWorkflowSnapshotPixels(t *testing.T, data []byte) {
	t.Helper()
	image, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if bounds := image.Bounds(); bounds.Dx() != 320 || bounds.Dy() != 180 {
		t.Fatalf("unexpected screenshot size: %v", bounds)
	}
	for _, xy := range [][2]int{{12, 12}, {40, 40}, {65, 65}} {
		r, g, b, _ := image.At(xy[0], xy[1]).RGBA()
		if r > 18*257 || g > 18*257 || b > 18*257 {
			t.Fatalf("privacy region shows raw pixels at %v: %d %d %d", xy, r>>8, g>>8, b>>8)
		}
	}
	r, g, b, _ := image.At(180, 30).RGBA()
	if r|g|b < 32*257 {
		t.Fatal("entire screenshot is black")
	}
}

func workflowSnapshotGateway(t *testing.T) (*Server, *directorCamera, string) {
	t.Helper()
	if app.Lite {
		t.Skip("screenshot workflow requires the Standard edition")
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("local FFmpeg required")
	}
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	frames, format := directorH264Fixture(t)
	cameraURL, camera := startDirectorCamera(t, format, frames)
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	web, err := Listen(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = web.Close() })
	ready := &snapshotTestListener{Listener: web.listener, ready: make(chan struct{})}
	web.listener = ready
	accounts := fmt.Sprintf(`[{"id":"viewer","role":"viewer","code":%q,"streams":["cam/mask"]},
		{"id":"wrong","role":"integration","code":%q,"workflows":["capture"],"snapshots":["cam"]},
		{"id":"granted","role":"integration","code":%q,"workflows":["capture"],"snapshots":["cam/mask"]}]`,
		randomLocalID(t), randomLocalID(t), randomLocalID(t))
	if err := web.ConfigureAccounts(accounts); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		RTSPListen: fmt.Sprintf("127.0.0.1:%d", loopbackPort(t)), LogLevel: "error",
		Filters: []config.Filter{{ID: "mask", Width: 320, Height: 180, FPS: 10, BitrateKbps: 500, GOP: 10,
			Layers: []config.FilterLayer{{Type: "mask", X: 0, Y: 0, Width: 80, Height: 80}}}},
		Sources: []config.Source{{ID: "cam", URL: cameraURL, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1,
			RTSPOutputs: []config.RTSPOutput{{Path: "mask", Filter: "mask", Username: randomLocalID(t), Password: randomLocalID(t)}}}},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	parsed, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := parsed.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	result := make(chan error, 1)
	go func() {
		result <- app.RunWithOptions(ctx, parsed, "workflow-snapshot-test", app.Options{Serve: web.Run})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-result:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not shut down")
		}
	})
	select {
	case <-ready.ready:
		return web, camera, web.Address()
	case <-time.After(5 * time.Second):
		t.Fatal("workbench did not become ready")
		return nil, nil, ""
	}
}

type snapshotTestListener struct {
	net.Listener
	once  sync.Once
	ready chan struct{}
}

func (l *snapshotTestListener) Accept() (net.Conn, error) {
	l.once.Do(func() { close(l.ready) })
	return l.Listener.Accept()
}
