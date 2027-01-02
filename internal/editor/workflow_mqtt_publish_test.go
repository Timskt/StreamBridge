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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
)

const fixedMQTTPublish = `{"client":"edge","destination":"ops","level":"warning"}`

func TestMQTTWorkflowPublishFixedDeclaration(t *testing.T) {
	for _, data := range []string{"", "null", `{"client":"edge","destination":"ops"}`,
		`{"client":"edge","destination":"ops","level":"unknown"}`,
		`{"client":"edge","destination":"ops","level":"warning","topic":"arbitrary/topic"}`,
		`{"client":"edge","destination":"+","level":"warning"}`,
		`{"client":"edge","client":"other","destination":"ops","level":"warning"}`,
		`{"Client":"edge","destination":"ops","level":"warning"}`,
		`{"client":"edge","destination":"ops","level":"warning","body":"data"}`,
	} {
		if err := validateWorkflowDeclaration(automation.GraphNode{ID: "notify", Action: workflowMQTTPublishAction, Payload: json.RawMessage(data)}); err == nil {
			t.Fatal("dynamic MQTT parameters accepted")
		}
	}
	node := automation.GraphNode{ID: "notify", Action: workflowMQTTPublishAction, Payload: json.RawMessage(fixedMQTTPublish), ValuePath: "/topic"}
	if validateWorkflowDeclaration(node) == nil {
		t.Fatal("event path accepted")
	}
	s := testEditor(t)
	const yaml = `id: plant-alarm
entry: notify
nodes:
  - id: notify
    action: mqtt_publish
    payload: {client: edge, destination: ops, level: warning}
`
	initial := graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: yaml}, 200)
	var draft workflowGraphCommand
	if json.Unmarshal(initial.Body.Bytes(), &draft) != nil || draft.Graph == nil {
		t.Fatal("MQTT YAML import failed")
	}
	out := graphCommand(t, s, workflowGraphCommand{Operation: "export_yaml", Graph: draft.Graph}, 200)
	if json.Unmarshal(out.Body.Bytes(), &draft) != nil || draft.YAML == "" {
		t.Fatal("MQTT YAML export failed")
	}
	reloaded := graphCommand(t, s, workflowGraphCommand{Operation: "import_yaml", YAML: draft.YAML}, 200)
	if initial.Body.String() != reloaded.Body.String() {
		t.Fatal("MQTT YAML round trip changed graph")
	}
}

func workflowPublishGateway(t *testing.T) (*Server, *net.TCPListener, func()) {
	t.Helper()
	s := testEditor(t)
	broker, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	cfg := historyLocalConfig(t)
	cfg.MQTT = config.MQTTConfig{Broker: "tcp://" + broker.Addr().String(), ClientID: "edge", TopicPrefix: "edge", KeepAliveSeconds: 15,
		WorkflowIDs: []string{"plant-alarm"}, WorkflowAccount: "granted", WorkflowRate: 32, PublishTriggers: true,
		WorkflowPublish: []config.MQTTDestination{{ID: "ops", Topic: "outgoing/ops"}, {ID: "supervisor", Topic: "outgoing/supervisor"}},
	}
	raw := historyYAML(t, cfg)
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return s, broker, func() { startWorkflowMQTTGateway(t, s) }
}

func startWorkflowMQTTGateway(t *testing.T, s *Server) func() {
	t.Helper()
	loaded, err := config.Load(s.path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	ready := &snapshotTestListener{Listener: s.listener, ready: make(chan struct{})}
	s.listener = ready
	go func() { done <- app.RunWithOptions(ctx, loaded, "mqtt-test", app.Options{Serve: s.Run}) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("MQTT gateway shutdown timed out")
		}
	})
	t.Cleanup(stop)
	select {
	case <-ready.ready:
	case <-time.After(5 * time.Second):
		t.Fatal("workbench startup timed out")
	}
	return stop
}

func connectWorkflowPublisher(t *testing.T, broker *net.TCPListener) *net.TCPConn {
	t.Helper()
	return connectWorkflowClient(t, broker, "edge/workflow/plant-alarm/trigger")
}

func connectWorkflowClient(t *testing.T, broker *net.TCPListener, topics ...string) *net.TCPConn {
	t.Helper()
	if err := broker.SetDeadline(time.Now().Add(6 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := broker.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, ok := readWorkflowPublishPacket(t, conn).(*packets.ConnectPacket); !ok {
		t.Fatal("expected CONNECT")
	}
	writeWorkflowPublishPacket(t, conn, packets.NewControlPacket(packets.Connack))
	subscribe, ok := readWorkflowPublishPacket(t, conn).(*packets.SubscribePacket)
	if !ok {
		t.Fatal("missing MQTT subscription")
	}
	slices.Sort(subscribe.Topics)
	slices.Sort(topics)
	if !slices.Equal(subscribe.Topics, topics) {
		t.Fatal("unexpected MQTT subscriptions")
	}
	ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
	ack.MessageID, ack.ReturnCodes = subscribe.MessageID, make([]byte, len(topics))
	writeWorkflowPublishPacket(t, conn, ack)
	return conn
}

func readWorkflowPublishPacket(t *testing.T, conn *net.TCPConn) packets.ControlPacket {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	packet, err := packets.ReadPacket(conn)
	if err != nil {
		t.Fatal(err)
	}
	return packet
}

func writeWorkflowPublishPacket(t *testing.T, conn *net.TCPConn, packet packets.ControlPacket) {
	t.Helper()
	if err := conn.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := packet.Write(conn); err != nil {
		t.Fatal(err)
	}
}

func verifyWorkflowPublishPacket(t *testing.T, conn *net.TCPConn, graph, origin string) mqttclient.WorkflowNotice {
	t.Helper()
	packet, ok := readWorkflowPublishPacket(t, conn).(*packets.PublishPacket)
	if !ok || packet.TopicName != "outgoing/ops" || packet.Qos != 0 || packet.Retain || packet.Dup || packet.MessageID != 0 {
		t.Fatal("unexpected message routing, QoS, or replay flags")
	}
	var body struct {
		Type     string
		Time     time.Time
		Workflow mqttclient.WorkflowNotice
	}
	decoder := json.NewDecoder(strings.NewReader(string(packet.Payload)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&body) != nil || body.Type != "streambridge.workflow" || body.Time.IsZero() || len(body.Workflow.Receipt) < 26 || body.Workflow.Revision == 0 ||
		body.Workflow.PublishCommand != (mqttclient.PublishCommand{Client: "edge", Destination: "ops", Level: "warning"}) || body.Workflow.Graph != graph || body.Workflow.Origin != origin {
		t.Fatal("invalid outgoing metadata")
	}
	return body.Workflow
}

func assertNoWorkflowPublish(t *testing.T, conn *net.TCPConn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(160 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	_, err := packets.ReadPacket(conn)
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatal("unexpected broker traffic or closed connection")
	}
}

func TestMQTTWorkflowPublishFakeBroker(t *testing.T) {
	s, broker, start := workflowPublishGateway(t)
	allowed := monitorAccount{ID: "granted", Code: rand.Text(), Role: "integration", Workflows: []string{"plant-alarm"}, MQTTPublish: []string{"edge/ops"}}
	denied := monitorAccount{ID: "other", Code: rand.Text(), Role: "integration", Workflows: allowed.Workflows, MQTTPublish: []string{"edge/supervisor"}}
	data, _ := json.Marshal([]monitorAccount{allowed, denied})
	if s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("failed to set up synthetic service accounts")
	}
	for _, grant := range []string{"edge/*", "edge/ops/extra", "/ops", "*"} {
		invalid := denied
		invalid.MQTTPublish = []string{grant}
		if invalid.validPermissions() {
			t.Fatal("non-exact grant accepted")
		}
	}
	invalid := allowed
	invalid.Workflows = nil
	if invalid.validPermissions() {
		t.Fatal("publish grant without workflow grant accepted")
	}
	start()
	conn := connectWorkflowPublisher(t, broker)
	graph := workflowGraphDefinition{ID: "plant-alarm", Entry: "notify", ReplayTTLSeconds: 30,
		Nodes: []automation.GraphNode{{ID: "notify", Action: workflowMQTTPublishAction, Payload: json.RawMessage(fixedMQTTPublish)}}}
	revision := uint64(0)
	save := func() {
		t.Helper()
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
		revision++
	}
	save()
	post := func(id, code string, want int) {
		t.Helper()
		req := workflowInputRequest(s, `{"event_id":"`+id+`","node_id":"graph.plant-alarm","payload":{"destination":"supervisor","client":"other","private":"fake-private-event"}}`)
		req.Header.Set("Authorization", "Bearer "+code)
		res := httptest.NewRecorder()
		s.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("trigger status %d want %d", res.Code, want)
		}
		if code != s.Code() && strings.Contains(res.Body.String(), "receipt") {
			t.Fatal("integration response exposed receipt")
		}
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "simulate", Graph: &graph, Payload: json.RawMessage(`{"private":"fake-private-event"}`)}, 200)
	graphCommand(t, s, workflowGraphCommand{Operation: "debug", Step: &graph.Nodes[0], Payload: json.RawMessage(`{}`)}, 200)
	post("denied", denied.Code, 403)
	for _, msg := range []mqttclient.WorkflowMessage{
		{GraphID: graph.ID, ID: "anonymous", PublishTriggers: true, Payload: []byte("{}")},
		{GraphID: graph.ID, ID: "flag-off", AccountID: allowed.ID, Payload: []byte("{}")},
		{GraphID: graph.ID, ID: "wrong-grant", AccountID: denied.ID, PublishTriggers: true, Payload: []byte("{}")},
	} {
		if !errors.Is(s.mqttWorkflowInput(t.Context(), msg), automation.ErrWorkflowNode) {
			t.Fatal("MQTT action accepted without both permissions")
		}
	}
	assertNoWorkflowPublish(t, conn)
	post("dedup", allowed.Code, 200)
	httpNotice := verifyWorkflowPublishPacket(t, conn, graph.ID, "http")
	post("dedup", allowed.Code, 409)
	send := func(id string) {
		t.Helper()
		packet := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
		packet.TopicName, packet.Payload = "edge/workflow/plant-alarm/trigger", []byte(`{"event_id":"`+id+`","payload":{"private":"fake-private-event"}}`)
		writeWorkflowPublishPacket(t, conn, packet)
	}
	send("dedup")
	send("mqtt-allowed")
	mqttNotice := verifyWorkflowPublishPacket(t, conn, graph.ID, "mqtt")
	if mqttNotice.Receipt == httpNotice.Receipt || mqttNotice.Revision != revision || mqttNotice.Node != "notify" {
		t.Fatal("workflow receipt metadata mismatch")
	}
	send("mqtt-allowed")
	graphCommand(t, s, workflowGraphCommand{Operation: "replay", ID: graph.ID, Revision: &revision, EventID: "dedup"}, 200)
	assertNoWorkflowPublish(t, conn)
	response := httptest.NewRecorder()
	s.ServeHTTP(response, workflowRequest(s, http.MethodGet, ""))
	var status struct {
		History    []automation.WorkflowExecution
		Deliveries []mqttclient.Delivery `json:"mqtt_deliveries"`
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &status) != nil || len(status.Deliveries) != 2 || len(status.History) != 2 {
		t.Fatal("missing receipt and execution history")
	}
	for i, notice := range []mqttclient.WorkflowNotice{mqttNotice, httpNotice} {
		if delivery := status.Deliveries[i]; delivery.Receipt != notice.Receipt || delivery.Outcome != "written" {
			t.Fatal("local write receipts were not attributed to the expected runs")
		}
	}
	if status.History[0].Trace[0].Outcome != "queued" || status.History[0].Trace[0].Receipt != httpNotice.Receipt {
		t.Fatal("missing execution confirmation")
	}
	checkWorkflowEnqueueMetrics(t, s, revision)
	if strings.Contains(response.Body.String(), "fake-private-event") || strings.Contains(response.Body.String(), broker.Addr().String()) {
		t.Fatal("diagnostic receipt carried private data")
	}
	graph.Nodes[0].Payload = json.RawMessage(`{"client":"edge","destination":"supervisor","level":"warning"}`)
	save()
	post("changed-grant", allowed.Code, 403)
	send("changed-mqtt-grant")
	assertNoWorkflowPublish(t, conn)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	graph.Nodes[0].Payload = json.RawMessage(fixedMQTTPublish)
	save()
	conn = connectWorkflowPublisher(t, broker)
	assertNoWorkflowPublish(t, conn)
	post("post-reconnect", allowed.Code, 200)
	_ = verifyWorkflowPublishPacket(t, conn, graph.ID, "http")
}

func TestMQTTWorkflowPublishCalendarInterval(t *testing.T) {
	s, broker, start := workflowPublishGateway(t)
	start()
	conn := connectWorkflowPublisher(t, broker)
	now := time.Now().UTC()
	graph := workflowGraphDefinition{ID: "plant-alarm", Entry: "notify", IntervalSeconds: 5,
		Schedule: &config.Schedule{TimeZone: "UTC", Start: now.Add(-30 * time.Minute).Format("15:04"),
			End: now.Add(30 * time.Minute).Format("15:04"), Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}},
		Nodes: []automation.GraphNode{{ID: "notify", Action: workflowMQTTPublishAction, Payload: json.RawMessage(fixedMQTTPublish)}}}
	revision := uint64(0)
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, http.StatusOK)
	first := verifyWorkflowPublishPacket(t, conn, graph.ID, "calendar_interval")
	second := verifyWorkflowPublishPacket(t, conn, graph.ID, "calendar_interval")
	if first.Receipt == second.Receipt || first.Node != graph.Entry || second.Node != graph.Entry || first.Revision != 1 || second.Revision != 1 {
		t.Fatal("scheduled notifications did not have distinct receipts for the active graph revision")
	}
	revision++
	graphCommand(t, s, workflowGraphCommand{Operation: "pause", ID: graph.ID, Revision: &revision}, http.StatusOK)
	if schedules := s.workflowScheduleStatus(); len(schedules) != 0 {
		t.Fatal("paused graph retained an active schedule")
	}
}

func TestMQTTWorkflowPublishBrowser(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_WORKFLOW_MQTT_PUBLISH_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_WORKFLOW_MQTT_PUBLISH_BROWSER=1 for Chrome integration")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("local Node.js required")
	}
	s, broker, start := workflowPublishGateway(t)
	start()
	conn := connectWorkflowPublisher(t, broker)
	out := os.Getenv("STREAMBRIDGE_TEST_ARTIFACTS")
	if out == "" {
		out = t.TempDir()
	} else if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, "node", "../../scripts/workflow-mqtt-publish-smoke.cjs")
	command.Env = append(os.Environ(), "STREAMBRIDGE_TEST_MQTT_PUBLISH_URL="+s.Address(), "STREAMBRIDGE_TEST_MQTT_PUBLISH_CODE="+s.Code(), "STREAMBRIDGE_TEST_MQTT_PUBLISH_OUT="+out)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("MQTT browser smoke: %v\n%s", err, strings.ReplaceAll(string(output), s.Code(), "[redacted]"))
	}
	for _, graph := range []string{"mqtt-ui-1366", "mqtt-ui-390"} {
		_ = verifyWorkflowPublishPacket(t, conn, graph, "manual")
	}
	assertNoWorkflowPublish(t, conn)
}
