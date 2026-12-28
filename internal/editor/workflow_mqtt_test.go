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
	"slices"
	"testing"
	"time"

	"github.com/eclipse/paho.mqtt.golang/packets"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
)

func TestMQTTWorkflowActionsRequireFixedDestinationAndClientGrant(t *testing.T) {
	graph := workflowScheduleExample()
	message := mqttclient.WorkflowMessage{GraphID: graph.ID}
	if !graph.permitsMQTT(message) {
		t.Fatal("fixed variable destination was rejected")
	}
	graph.Nodes[0].Payload = nil
	if graph.permitsMQTT(message) {
		t.Fatal("untrusted full action payload accepted")
	}
	for _, action := range []string{"recording_trigger", "director_scene"} {
		graph = workflowScheduleExample()
		graph.Nodes = append(graph.Nodes, automation.GraphNode{ID: "control", Action: action, Payload: json.RawMessage(`{"source":"cam"}`)})
		if graph.permitsMQTT(message) {
			t.Fatal("graph allowed without client permission", action)
		}
		grant := message
		grant.RecordingTriggers = action == "recording_trigger"
		grant.SceneTriggers = action == "director_scene"
		if !graph.permitsMQTT(grant) {
			t.Fatal("fixed action with client permission rejected", action)
		}
	}
}

func TestMQTTWorkflowSharesHTTPConcurrencyAndDebounce(t *testing.T) {
	s := testEditor(t)
	s.startWorkflowScheduler(t.Context())
	defer s.stopWorkflowScheduler()
	graph := workflowScheduleExample()
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	workflow, err := s.workflowForEditor()
	if err != nil {
		t.Fatal(err)
	}
	message := mqttclient.WorkflowMessage{ID: "from-mqtt", GraphID: graph.ID, Payload: []byte(`{"trigger":"edge"}`)}
	_, err = workflow.Trigger(t.Context(), automation.WorkflowEvent{ID: "other", NodeID: "set_variable"}, func(ctx context.Context, _ automation.WorkflowNode, _ automation.WorkflowEvent) error {
		if got := s.mqttWorkflowInput(ctx, message); !errors.Is(got, automation.ErrWorkflowConcurrency) {
			t.Fatalf("MQTT bypassed shared concurrency: %v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	revision++
	graph.DebounceMS = 150
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	response := httptest.NewRecorder()
	s.ServeHTTP(response, workflowInputRequest(s, `{"event_id":"from-http","node_id":"graph.sensor","payload":{"trigger":"superseded"}}`))
	if response.Code != http.StatusAccepted {
		t.Fatal("HTTP event not debounced", response.Code)
	}
	if err = s.mqttWorkflowInput(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	if err = s.mqttWorkflowInput(t.Context(), message); !errors.Is(err, automation.ErrWorkflowDuplicate) {
		t.Fatal("duplicate not blocked", err)
	}
	if workflow.PendingCount() != 1 {
		t.Fatal("expected one pending item for HTTP and MQTT combined")
	}
	revision++
	graphCommand(t, s, workflowGraphCommand{Operation: "pause", ID: graph.ID, Revision: &revision}, 200)
	if workflow.PendingCount() != 0 || !errors.Is(s.mqttWorkflowInput(t.Context(), message), errWorkflowGraphPaused) {
		t.Fatal("paused MQTT graph must cancel pending work and block further events")
	}
}

func TestMQTTWorkflowAccountRechecksDestination(t *testing.T) {
	s := testEditor(t)
	graph := workflowScheduleExample()
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	s.accounts = []monitorAccount{
		{ID: "relay", Role: "integration", Workflows: []string{graph.ID}, Write: []string{"web:last_event"}},
		{ID: "unrelated", Role: "integration", Workflows: []string{"other"}, Write: []string{"web:last_event"}},
		{ID: "reader", Role: "viewer", Streams: []string{"cam"}},
	}
	event := mqttclient.WorkflowMessage{GraphID: graph.ID, ID: "reading", Payload: []byte(`{"trigger":"ok"}`)}
	for _, account := range []string{"missing", "reader", "unrelated"} {
		event.AccountID = account
		if !errors.Is(s.mqttWorkflowInput(t.Context(), event), automation.ErrWorkflowNode) {
			t.Fatal("unexpected account admission", account)
		}
	}
	event.AccountID = "relay"
	if err := s.mqttWorkflowInput(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	revision++
	graph.Nodes[0].Payload = json.RawMessage(`{"namespace":"business","key":"last_event","type":"string","ttl_seconds":60}`)
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	event.ID = "new-reading"
	if !errors.Is(s.mqttWorkflowInput(t.Context(), event), automation.ErrWorkflowNode) {
		t.Fatal("changed destination accepted")
	}
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.Get(variablePrincipal, "business", "last_event"); ok || err != nil {
		t.Fatal("denied event mutated state", err)
	}
}

func TestMQTTWorkflowBrokerToWebAndTTL(t *testing.T) {
	for _, account := range []string{"", "sensor-relay"} {
		t.Run("account="+account, func(t *testing.T) { testMQTTWorkflowBroker(t, account) })
	}
}

func testMQTTWorkflowBroker(t *testing.T, account string) {
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "")
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	s := testEditor(t)
	graph := workflowScheduleExample()
	graph.Nodes[0].Payload = json.RawMessage(`{"namespace":"business","key":"temperature","type":"number","ttl_seconds":1}`)
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	cfg := historyLocalConfig(t)
	if account != "" {
		accounts, err := json.Marshal([]monitorAccount{{ID: account, Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Write: []string{"business:temperature"}}})
		if err != nil || s.ConfigureAccounts(string(accounts)) != nil {
			t.Fatal("configure MQTT service account")
		}
	}
	cfg.MQTTClients = []config.MQTTConfig{{WorkflowAccount: account, SceneTriggers: account != "", RecordingTriggers: account != "", Broker: "tcp://" + listener.Addr().String(), TopicPrefix: "edge", ClientID: "gateway", WorkflowIDs: []string{graph.ID}, WorkflowRate: 8}}
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if err = app.RunWithOptions(t.Context(), loaded, "test", app.Options{}); err == nil {
		t.Fatal("MQTT workflow configuration was silently ignored without --web")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- app.RunWithOptions(ctx, loaded, "test", app.Options{Serve: s.Run}) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("broker client or workflow server failed to shut down")
		}
	}()
	if err = listener.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	read := func() packets.ControlPacket {
		t.Helper()
		packet, err := packets.ReadPacket(conn)
		if err != nil {
			t.Fatal(err)
		}
		return packet
	}
	write := func(packet packets.ControlPacket) {
		t.Helper()
		if err := packet.Write(conn); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := read().(*packets.ConnectPacket); !ok {
		t.Fatal("missing CONNECT")
	}
	write(packets.NewControlPacket(packets.Connack))
	sub := read().(*packets.SubscribePacket)
	slices.Sort(sub.Topics)
	want := []string{"edge/workflow/sensor/trigger"}
	if account == "" {
		want = append([]string{"edge/+/+"}, want...)
	}
	if !slices.Equal(sub.Topics, want) {
		t.Fatal("unexpected subscription", sub.Topics)
	}
	ack := packets.NewControlPacket(packets.Suback).(*packets.SubackPacket)
	ack.MessageID = sub.MessageID
	ack.ReturnCodes = make([]byte, len(sub.Topics))
	write(ack)
	const topic = "edge/workflow/sensor/trigger"
	publish := func(path, body string, retained, duplicate bool) {
		pkt := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
		pkt.TopicName, pkt.Payload, pkt.Retain, pkt.Dup = path, []byte(body), retained, duplicate
		write(pkt)
	}
	const data = `{"event_id":"reading-1","payload":{"trigger":9007199254740993}}`
	publish("edge/workflow/unknown/trigger", data, false, false)
	publish(topic, `{"event_id":"retained","payload":{"trigger":0}}`, true, false)
	publish(topic, `{"event_id":"duplicate","payload":{"trigger":0}}`, false, true)
	publish(topic, `{"event_id":"override","node_id":"set_variable","payload":{"trigger":0}}`, false, false)
	publish(topic, data, false, false)
	publish(topic, data, false, false)
	query := func(path string) int {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, s.Address()+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+s.Code())
		response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode == 200 {
			var result struct {
				Variable variableView `json:"variable"`
			}
			if err = json.NewDecoder(response.Body).Decode(&result); err != nil || result.Variable.ValueJSON != "9007199254740993" || result.Variable.Revision != 1 {
				t.Fatal("unexpected MQTT value, revision or precision", err)
			}
		}
		return response.StatusCode
	}
	key := "/api/variables?namespace=business&key=temperature"
	deadline := time.Now().Add(5 * time.Second)
	for query(key) != 200 {
		if time.Now().After(deadline) {
			t.Fatal("no MQTT update through the web API")
		}
		time.Sleep(15 * time.Millisecond)
	}
	response := httptest.NewRecorder()
	s.ServeHTTP(response, workflowInputRequest(s, `{"event_id":"reading-1","node_id":"graph.sensor","payload":{"trigger":42}}`))
	if response.Code != http.StatusConflict || response.Header().Get("X-Workflow-Reason") != "duplicate" {
		t.Fatal("HTTP replay bypassed MQTT dedup", response.Code)
	}
	for query(key) != 404 {
		if time.Now().After(deadline) {
			t.Fatal("MQTT variable did not expire")
		}
		time.Sleep(50 * time.Millisecond)
	}
	workflow, err := s.workflowForEditor()
	if err != nil {
		t.Fatal(err)
	}
	history := workflow.History()
	if len(history) != 1 || history[0].Origin != "mqtt" || !history[0].Success || history[0].EventID != "reading-1" {
		t.Fatal("unexpected MQTT execution history")
	}
	cancel()
}
