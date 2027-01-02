//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
)

const fixedWorkflowGBPause = `{"source":"cam","id":"primary","device_id":"device-one","action":"pause"}`

func TestWorkflowGBPlaybackFixedDeclaration(t *testing.T) {
	for _, data := range []string{
		"", "null", "{}", "[]",
		`{"source":"cam","id":"primary","device_id":"device-one","action":"enable"}`,
		`{"source":"cam","id":"primary","device_id":"device-one","action":"pause","revision":2}`,
		`{"source":"cam","id":"primary","device_id":"device-one","action":"pause","action":"resume"}`,
		`{"Source":"cam","id":"primary","device_id":"device-one","action":"pause"}`,
		`{"source":"cam/mask","id":"primary","device_id":"device-one","action":"pause"}`,
		`{"source":"cam#wide#small","id":"primary","device_id":"device-one","action":"pause"}`,
		`{"source":"cam","id":"primary","device_id":"*","action":"pause"}`,
	} {
		node := automation.GraphNode{ID: "policy", Action: workflowGBPlaybackAction, Payload: json.RawMessage(data)}
		if validateWorkflowDeclaration(node) == nil {
			t.Fatalf("invalid fixed command accepted: %s", data)
		}
	}
	node := automation.GraphNode{ID: "policy", Action: workflowGBPlaybackAction, Payload: json.RawMessage(fixedWorkflowGBPause), ValuePath: "/device_id"}
	if validateWorkflowDeclaration(node) == nil {
		t.Fatal("event field mapping accepted")
	}
	for _, grant := range []string{"cam/*/device-one/pause", "cam/primary/device-one/*", "cam/primary/device-one/pause/extra", "cam/primary/device-one", "cam#wide#/primary/device-one/pause"} {
		if validGBPlaybackGrant(grant) {
			t.Fatalf("invalid grant accepted: %s", grant)
		}
	}
	s := testEditor(t)
	const yaml = `id: plant-alarm
entry: action
nodes:
  - id: action
    action: gb_playback
    payload: {source: 'cam#wide', id: primary, device_id: device-wide, action: reset}
`
	imported := graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: yaml}, 200)
	var draft workflowGraphCommand
	if json.Unmarshal(imported.Body.Bytes(), &draft) != nil || draft.Graph == nil {
		t.Fatal("GB policy YAML import failed")
	}
	exported := graphCommand(t, s, workflowGraphCommand{Operation: "export_yaml", Graph: draft.Graph}, 200)
	if json.Unmarshal(exported.Body.Bytes(), &draft) != nil || draft.YAML == "" {
		t.Fatal("GB policy YAML export failed")
	}
	reloaded := graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: draft.YAML}, 200)
	if imported.Body.String() != reloaded.Body.String() {
		t.Fatal("GB policy YAML round trip changed graph")
	}
}

func TestWorkflowGBPlaybackGatewayAndBroker(t *testing.T) {
	broker, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer broker.Close()
	allowed := monitorAccount{ID: "granted", Code: rand.Text(), Role: "integration", Workflows: []string{"plant-alarm"}, GBPlayback: []string{"cam/primary/device-one/pause", "cam#wide/primary/device-wide/pause"}}
	denied := monitorAccount{ID: "other", Code: rand.Text(), Role: "integration", Workflows: allowed.Workflows, GBPlayback: []string{"cam/primary/device-one/resume"}}
	invalid := allowed
	invalid.Workflows = nil
	if invalid.validPermissions() {
		t.Fatal("GB grant accepted without workflow grant")
	}
	s := startGBPlaybackEditorWith(t, func(s *Server, cfg *config.Config) {
		accounts, _ := json.Marshal([]monitorAccount{allowed, denied})
		if err := s.ConfigureAccounts(string(accounts)); err != nil {
			t.Fatal(err)
		}
		target := cfg.Sources[0].Targets[0]
		target.DeviceID, target.ChannelID = "device-wide", "device-wide"
		cfg.Sources[0].VirtualChannels = []config.VirtualChannel{{ID: "wide", X: 0, Y: 0, Width: 320, Height: 240, Targets: []config.Platform{target}}}
		cfg.MQTT = config.MQTTConfig{Broker: "tcp://" + broker.Addr().String(), ClientID: "edge", TopicPrefix: "edge", KeepAliveSeconds: 15,
			WorkflowIDs: []string{"plant-alarm"}, WorkflowAccount: allowed.ID, WorkflowRate: 32, GBPlaybackTriggers: true}
	})
	conn := connectWorkflowPublisher(t, broker)
	var revision uint64
	graph := &workflowGraphDefinition{ID: "plant-alarm", Entry: "policy", ReplayTTLSeconds: 30,
		Nodes: []automation.GraphNode{{ID: "policy", Action: workflowGBPlaybackAction, Payload: json.RawMessage(fixedWorkflowGBPause)}}}
	save := func() {
		t.Helper()
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: graph, Revision: &revision}, 200)
		revision++
	}
	post := func(id, code string, want int) {
		t.Helper()
		const payload = `{"source":"cam#wide","id":"backup","device_id":"device-two","action":"resume"}`
		req := workflowInputRequest(s, `{"event_id":"`+id+`","node_id":"graph.plant-alarm","payload":`+payload+`}`)
		req.Header.Set("Authorization", "Bearer "+code)
		res := httptest.NewRecorder()
		s.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("event %s status %d want %d", id, res.Code, want)
		}
	}
	selection := func(source, id, device string) app.GBPlaybackTarget {
		t.Helper()
		value, err := s.gateway.GBPlaybackSelection(source, id, device)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	assertPolicy := func(source, device, want string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			value, err := readGBPlaybackStatus(t.Context(), s)
			if err == nil {
				for _, item := range value.Sources {
					if item.ID != source {
						continue
					}
					for _, target := range item.Targets {
						if target.DeviceID == device && target.PlaybackOverride == want && target.PlaybackPaused == (want == "pause" || (want == "" && target.PlaybackPausedDefault)) {
							return
						}
					}
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("policy %s/%s did not become %q", source, device, want)
	}
	setAction := func(source, device, action string) {
		t.Helper()
		data, err := json.Marshal(workflowGBPlaybackCommand{Source: source, ID: "primary", DeviceID: device, Action: action})
		if err != nil {
			t.Fatal(err)
		}
		graph.Nodes[0].Payload = data
		save()
	}
	save()
	original := selection("cam", "primary", "device-one")
	backup := selection("cam", "backup", "device-two")
	wide := selection("cam#wide", "primary", "device-wide")
	graphCommand(t, s, workflowGraphCommand{Operation: "simulate", Graph: graph, Payload: json.RawMessage("{}")}, 200)
	graphCommand(t, s, workflowGraphCommand{Operation: "debug", Step: &graph.Nodes[0], Payload: json.RawMessage("{}")}, 200)
	post("denied", denied.Code, 403)
	for _, message := range []mqttclient.WorkflowMessage{
		{GraphID: graph.ID, ID: "no-account", GBPlaybackTriggers: true},
		{GraphID: graph.ID, ID: "no-flag", AccountID: allowed.ID},
		{GraphID: graph.ID, ID: "wrong-action", AccountID: denied.ID, GBPlaybackTriggers: true},
	} {
		message.Payload = []byte("{}")
		if !errors.Is(s.mqttWorkflowInput(t.Context(), message), automation.ErrWorkflowNode) {
			t.Fatal("MQTT executed without both permissions")
		}
	}
	if selection("cam", "primary", "device-one") != original {
		t.Fatal("unapproved or simulated action changed policy")
	}
	post("accepted-pause", allowed.Code, 200)
	post("accepted-pause", allowed.Code, 409)
	assertPolicy("cam", "device-one", "pause")
	if selection("cam", "backup", "device-two") != backup || selection("cam#wide", "primary", "device-wide") != wide {
		t.Fatal("external payload overrode selected target")
	}
	replayRevision := revision
	setAction("cam", "device-one", "resume")
	post("stale-grant", allowed.Code, 403)
	post("accepted-resume", denied.Code, 200)
	resumed := selection("cam", "primary", "device-one")
	graphCommand(t, s, workflowGraphCommand{Operation: "replay", ID: graph.ID, Revision: &replayRevision, EventID: "accepted-pause"}, 200)
	if selection("cam", "primary", "device-one") != resumed {
		t.Fatal("isolated replay changed live policy")
	}
	request := app.GBPlaybackCommand{Source: "cam", Action: "reset", Targets: []app.GBPlaybackTarget{original}}
	if _, err := s.gateway.SetGBPlayback(request); !errors.Is(err, app.ErrGBPlaybackRevision) {
		t.Fatal("stale live policy revision accepted")
	}
	assertPolicy("cam", "device-one", "resume")
	setAction("cam", "device-one", "reset")
	post("reset", s.Code(), 200)
	assertPolicy("cam", "device-one", "")
	parent := selection("cam", "primary", "device-one")
	setAction("cam#wide", "device-wide", "pause")
	packet := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
	packet.TopicName = "edge/workflow/plant-alarm/trigger"
	packet.Payload = []byte(`{"event_id":"mqtt-virtual","payload":{"source":"cam","action":"resume"}}`)
	writeWorkflowPublishPacket(t, conn, packet)
	assertPolicy("cam#wide", "device-wide", "pause")
	if selection("cam", "primary", "device-one") != parent || selection("cam", "backup", "device-two") != backup {
		t.Fatal("virtual target action reached another registration")
	}
	setAction("cam", "missing-device", "pause")
	post("missing", s.Code(), 422)
	response := httptest.NewRecorder()
	s.ServeHTTP(response, workflowRequest(s, http.MethodGet, ""))
	if !strings.Contains(response.Body.String(), "运行中的 GB 目标不存在或有重名") {
		t.Fatal("failed target is missing a useful execution reason")
	}
	loaded, err := config.Load(s.path)
	if err != nil || loaded.Sources[0].Targets[0].PlaybackPaused || !loaded.Sources[0].Targets[1].PlaybackPaused || loaded.Sources[0].VirtualChannels[0].Targets[0].PlaybackPaused {
		t.Fatal("workflow changed saved admission defaults")
	}
}

func TestWorkflowGBPlaybackBrowser(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_WORKFLOW_GB_PLAYBACK_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_WORKFLOW_GB_PLAYBACK_BROWSER=1 to run the browser integration")
	}
	s := startGBPlaybackEditorWith(t, func(_ *Server, cfg *config.Config) {
		const deviceID = "34020000001320000001"
		source := &cfg.Sources[0]
		target := &source.Targets[0]
		target.DeviceID = deviceID
		target.ChannelID = deviceID
		atLimit, overLimit, virtual, hidden := *target, *target, *target, *target
		atLimit.ID, atLimit.DeviceID, atLimit.ChannelID = strings.Repeat("t", 128), "device-limit", "device-limit"
		overLimit.ID, overLimit.DeviceID, overLimit.ChannelID = strings.Repeat("t", 129), "device-long", "device-long"
		virtual.DeviceID, virtual.ChannelID = "device-virtual", "device-virtual"
		hidden.DeviceID, hidden.ChannelID = "device-hidden", "device-hidden"
		cfg.Sources = append(cfg.Sources,
			config.Source{ID: "limits", URL: source.URL, OnDemand: true, Targets: []config.Platform{atLimit, overLimit},
				VirtualChannels: []config.VirtualChannel{{ID: strings.Repeat("v", 128), Name: "边界画面", Width: 320, Height: 240, Targets: []config.Platform{virtual}}}},
			config.Source{ID: strings.Repeat("s", 129), URL: source.URL, OnDemand: true, Targets: []config.Platform{hidden}})
	})
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "scripts", "workflow-gb-playback-smoke.cjs"))
	cmd.Env = append(os.Environ(), "STREAMBRIDGE_LIVE_URL="+s.Address(), "STREAMBRIDGE_LIVE_CODE="+s.Code())
	data, err := cmd.CombinedOutput()
	message := strings.ReplaceAll(string(data), s.Code(), "[redacted]")
	if err != nil {
		t.Fatalf("GB workflow browser: %v\n%s", err, message)
	}
	t.Log(strings.TrimSpace(message))
}
