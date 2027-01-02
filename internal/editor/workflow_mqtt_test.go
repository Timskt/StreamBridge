//go:build !lite && !liteweb

package editor

import (
	"bytes"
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

func TestWorkflowAuditBoundMQTTBroker(t *testing.T) {
	s, broker, cfg := variableInputFixture(t)
	if err := s.ConfigureVariableNamespaces(&cfg); err != nil {
		t.Fatal(err)
	}
	library, graph := sharedActionFixture()
	var revision uint64
	for _, g := range []*workflowGraphDefinition{&library, &graph} {
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: g, Revision: &revision}, 200)
		revision++
	}
	grants := monitorAccount{ID: "relay", Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID},
		Write: []string{"web:last_event", "web:report"}}
	data, err := json.Marshal([]monitorAccount{grants})
	if err != nil || s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("could not configure bound broker")
	}
	cfg.MQTT.WorkflowIDs = []string{graph.ID}
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	stop := startWorkflowMQTTGateway(t, s)
	const topic = "edge/workflow/caller/trigger"
	conn := connectWorkflowClient(t, broker, topic, "edge/variable/room/set", "edge/variable/alarm/set", "edge/variable/report/set")
	packet := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
	packet.TopicName, packet.Payload = topic, []byte(`{"event_id":"private-first","payload":{"trigger":"private-reading"}}`)
	writeWorkflowPublishPacket(t, conn, packet)
	writeWorkflowPublishPacket(t, conn, packet)
	sendVariablePacket(t, conn, "room", `{"event_id":"private-denied","value":123}`)
	sendVariablePacket(t, conn, "report", `{"event_id":"private-valid","value":{}}`)
	waitVariableReadback(t, s, "namespace=web&key=report", "{}")
	waitVariableReadback(t, s, "namespace=web&key=last_event", `"private-reading"`)
	// A write becomes visible just before the input handler returns.
	var items []workflowAuditRecord
	deadline := time.Now().Add(3 * time.Second)
	for {
		items = readWorkflowAudit(t, s, "").Records
		if len(items) == 6 || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(items) != 6 || items[0].State != "succeeded" || items[1].Decision != "denied" || items[2].Reason != "duplicate" ||
		items[3].State != "succeeded" || items[3].Scripts != 1 || items[3].Action != "set_variable" {
		t.Fatal("wrong broker attribution or redelivery outcome")
	}
	for _, item := range items[:4] {
		if item.Origin != "mqtt" || item.Account != grants.ID || item.Role != "integration" {
			t.Fatal("bound MQTT operation lost its caller")
		}
	}
	stop()
	if len(s.workflowAuditView("").Records) != 0 {
		t.Fatal("server shutdown retained broker operations")
	}
}

func TestMQTTWorkflowBrokerToWebAndTTL(t *testing.T) {
	for _, account := range []string{"", "sensor-relay"} {
		t.Run("account="+account, func(t *testing.T) { testMQTTWorkflowBroker(t, account, false) })
	}
}

func TestWorkflowActionReferenceMQTTBrokerToWebAndTTL(t *testing.T) {
	testMQTTWorkflowBroker(t, "sensor-relay", true)
}

func testMQTTWorkflowBroker(t *testing.T, account string, shared bool) {
	t.Setenv("STREAMBRIDGE_PERSIST_VARIABLES", "")
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	pausedBroker, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer pausedBroker.Close()
	s := testEditor(t)
	graph := workflowScheduleExample()
	graph.Nodes[0].Payload = json.RawMessage(`{"namespace":"business","key":"temperature","type":"number","ttl_seconds":1}`)
	cfg := historyLocalConfig(t)
	var revision uint64
	if account != "" {
		const appearanceFilter = "alarm-display"
		const stateKey = "reading.hot"
		cfg.Sources[0].RTSPOutputs[0].Filter = appearanceFilter
		cfg.Filters = []config.Filter{{ID: appearanceFilter, Layers: []config.FilterLayer{{
			Type: "text", Text: "Alert", Appearance: &config.AppearanceRule{ID: "notice", Mode: "event", Event: "alarm", DurationSeconds: 30},
		}}}}
		graph.Nodes = append(graph.Nodes, automation.GraphNode{ID: "appear", Next: graph.Entry, Action: "appearance", Payload: json.RawMessage(`{"source":"camera","filter":"alarm-display","rule":"notice","action":"trigger","event":"alarm"}`)})
		graph.Nodes[0].ValuePath = "/event/trigger"
		graph.Nodes = append(graph.Nodes, automation.GraphNode{ID: "threshold", Next: "appear", Hysteresis: &automation.WorkflowHysteresis{
			Namespace: "business", Key: stateKey, Path: "/trigger", High: json.RawMessage("9007199254740993"), Low: json.RawMessage("27"), TTLSeconds: 60,
		}})
		library := &workflowGraphDefinition{ID: "sensor-library", Paused: true, Entry: "calc", Nodes: []automation.GraphNode{
			{ID: "calc", Script: `trigger = read("/trigger")`},
		}}
		if shared {
			// Keep the external event and the direct-action control case identical.
			// Only the destination declarations move to the paused library.
			for _, index := range []int{1, 0} {
				step := graph.Nodes[index]
				library.Nodes[len(library.Nodes)-1].Next = step.ID
				ref := &automation.GraphActionReference{Workflow: library.ID, Node: step.ID, Action: step.Action}
				graph.Nodes[index] = automation.GraphNode{ID: step.ID, Next: step.Next, ActionRef: ref}
				step.ShareAction, step.Next = true, ""
				library.Nodes = append(library.Nodes, step)
			}
		}
		graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: library, Revision: &revision}, http.StatusOK)
		revision++
		graph.Nodes = append(graph.Nodes, automation.GraphNode{ID: "project", Next: "threshold", ScriptRef: &automation.GraphScriptReference{Workflow: library.ID, Node: "calc"}})
		graph.Entry = "project"
		grants := monitorAccount{ID: account, Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID},
			Read: []string{"business:" + stateKey}, Write: []string{"business:temperature", "business:" + stateKey},
			Appearances: []string{"camera/alarm-display/notice/trigger/alarm"}}
		writeOnly := grants
		writeOnly.ID, writeOnly.Code, writeOnly.Read = "write-only", rand.Text(), nil
		accounts, err := json.Marshal([]monitorAccount{grants, writeOnly})
		if err != nil || s.ConfigureAccounts(string(accounts)) != nil {
			t.Fatal("configure MQTT service account")
		}
	}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	if account != "" {
		event := mqttclient.WorkflowMessage{ID: "narrow-permissions", GraphID: graph.ID, Payload: []byte(`{"trigger":9007199254740993}`), SceneTriggers: true}
		if !errors.Is(s.mqttWorkflowInput(t.Context(), event), automation.ErrWorkflowNode) {
			t.Fatal("MQTT admitted threshold access without a service identity")
		}
		event.AccountID = "write-only"
		if !errors.Is(s.mqttWorkflowInput(t.Context(), event), automation.ErrWorkflowNode) {
			t.Fatal("MQTT admitted a write-only threshold state grant")
		}
		event.AccountID, event.SceneTriggers = account, false
		if !errors.Is(s.mqttWorkflowInput(t.Context(), event), automation.ErrWorkflowNode) {
			t.Fatal("MQTT accepted a rule trigger without the client scene flag")
		}
	}
	cfg.MQTTClients = []config.MQTTConfig{{WorkflowAccount: account, SceneTriggers: account != "", RecordingTriggers: account != "", Broker: "tcp://" + listener.Addr().String(), TopicPrefix: "edge", ClientID: "gateway", WorkflowIDs: []string{graph.ID}, WorkflowRate: 8}}
	cfg.MQTT = config.MQTTConfig{Disabled: true, Broker: "tcp://" + pausedBroker.Addr().String(), ClientID: "paused", WorkflowIDs: []string{graph.ID}}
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
	const data = `{"event_id":"reading-1","payload":{"trigger":9007199254740993,"source":"unconfigured","event":"wrong"}}`
	publish("edge/workflow/unknown/trigger", data, false, false)
	publish(topic, `{"event_id":"retained","payload":{"trigger":0}}`, true, false)
	publish(topic, `{"event_id":"duplicate","payload":{"trigger":0}}`, false, true)
	publish(topic, `{"event_id":"override","node_id":"set_variable","payload":{"trigger":0}}`, false, false)
	publish(topic, data, false, false)
	publish(topic, data, false, false)
	wantRevision := uint64(1)
	if account != "" {
		wantRevision++ // the threshold state is the first mutation in this graph
	}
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
			if err = json.NewDecoder(response.Body).Decode(&result); err != nil || result.Variable.ValueJSON != "9007199254740993" || result.Variable.Revision != wantRevision {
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
	if account != "" {
		variables, err := s.variableStoreForEditor()
		if err != nil {
			t.Fatal(err)
		}
		state, found, err := variables.Get(variablePrincipal, "business", "reading.hot")
		if err != nil || !found || string(state.JSON) != "true" {
			t.Fatal("bound broker event did not update the Boolean threshold state")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.Address()+"/api/director", bytes.NewBufferString(`{"source":"camera","filter":"alarm-display","action":"status"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+s.Code())
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", s.Address())
		response, err := (&http.Client{Timeout: 3 * time.Second}).Do(request)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Current app.DirectorStatus `json:"current"`
		}
		err = json.NewDecoder(response.Body).Decode(&result)
		response.Body.Close()
		rules := result.Current.Appearances
		if err != nil || response.StatusCode != http.StatusOK || len(rules) != 1 || rules[0].ID != "notice" || rules[0].Mode != "event" || rules[0].State != "active" {
			t.Fatalf("MQTT event did not apply the configured rule: status %d, rules %+v, err %v", response.StatusCode, rules, err)
		}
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
	if account != "" && (len(history[0].Trace) != 4 || history[0].Trace[0].ID != "project" || history[0].Trace[0].Action != "script") {
		t.Fatalf("bound MQTT event did not use the caller's reference: %+v", history[0].Trace)
	}
	if err := pausedBroker.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	unexpected, err := pausedBroker.AcceptTCP()
	if err == nil {
		unexpected.Close()
		t.Fatal("paused MQTT client connected")
	}
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatal(err)
	}
	cancel()
}
