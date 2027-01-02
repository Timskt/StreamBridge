//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strconv"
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

func variableInputFixture(t *testing.T) (*Server, *net.TCPListener, config.Config) {
	t.Helper()
	s := testEditor(t)
	broker, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	cfg := historyLocalConfig(t)
	cfg.VariableNamespaces = config.VariableScopes{customNamespace}
	cfg.VariablePersistence = new(true)
	cfg.MQTT = config.MQTTConfig{
		Broker: "tcp://" + broker.Addr().String(), ClientID: "meter", TopicPrefix: "edge", WorkflowRate: 32, WorkflowAccount: "relay", KeepAliveSeconds: 60,
		VariableInputs: []config.MQTTVariableInput{
			{ID: "room", Namespace: customNamespace, Key: "reading", Type: "number", TTLSeconds: 600},
			{ID: "alarm", Namespace: "business", Key: "hot", Type: "bool", TTLSeconds: 1},
			{ID: "report", Namespace: "web", Key: "report", Type: "object", TTLSeconds: 600},
		},
	}
	cfg.MQTTClients = []config.MQTTConfig{{Broker: cfg.MQTT.Broker, ClientID: "standby", TopicPrefix: "backup", Disabled: true, WorkflowAccount: "relay",
		VariableInputs: []config.MQTTVariableInput{{ID: "room", Namespace: "business", Key: "summary", Type: "string", TTLSeconds: 30}}}}
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	return s, broker, cfg
}

func startVariableSubscriber(t *testing.T, s *Server, broker *net.TCPListener, grants ...string) (*net.TCPConn, func()) {
	t.Helper()
	if err := s.ConfigureVariableNamespaces(nil); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal([]monitorAccount{{ID: "relay", Role: "integration", Code: rand.Text(), Write: grants}})
	if err != nil || s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("could not configure direct write account")
	}
	stop := startWorkflowMQTTGateway(t, s)
	conn := connectWorkflowClient(t, broker, "edge/variable/room/set", "edge/variable/alarm/set", "edge/variable/report/set")
	return conn, stop
}

func sendVariablePacket(t *testing.T, conn *net.TCPConn, alias, data string) {
	t.Helper()
	pkt := packets.NewControlPacket(packets.Publish).(*packets.PublishPacket)
	pkt.TopicName, pkt.Payload = "edge/variable/"+alias+"/set", []byte(data)
	writeWorkflowPublishPacket(t, conn, pkt)
}

func waitVariableReadback(t *testing.T, s *Server, path, value string) variableView {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(5 * time.Second)
	for {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.Address()+"/api/variables?"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+s.Code())
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Variable variableView `json:"variable"`
		}
		err = json.NewDecoder(response.Body).Decode(&result)
		response.Body.Close()
		if value == "" && response.StatusCode == http.StatusNotFound {
			return variableView{}
		}
		if response.StatusCode == http.StatusOK && err == nil && result.Variable.ValueJSON == value {
			return result.Variable
		}
		if time.Now().After(deadline) {
			t.Fatal("direct MQTT input did not reach expected authenticated readback", response.StatusCode)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestMQTTVariableFakeBrokerRestoreAndRevoke(t *testing.T) {
	s, broker, cfg := variableInputFixture(t)
	if err := app.RunWithOptions(t.Context(), &cfg, "mqtt-test", app.Options{}); err == nil {
		t.Fatal("missing workbench allowed MQTT direct input")
	}
	conn, stop := startVariableSubscriber(t, s, broker, "user.line1:reading", "business:hot", "web:report")
	sendVariablePacket(t, conn, "room", `{"event_id":"one","value":3,"ttl_seconds":1}`)
	sendVariablePacket(t, conn, "room", `{"event_id":"one","value":4,"key":"other"}`)
	sendVariablePacket(t, conn, "unknown", `{"event_id":"one","value":2}`)
	sendVariablePacket(t, conn, "room", `{"event_id":"one","value":9007199254740993}`)
	sendVariablePacket(t, conn, "room", `{"event_id":"one","value":0}`)
	sendVariablePacket(t, conn, "alarm", `{"event_id":"one","value":true}`)
	sendVariablePacket(t, conn, "report", `{"event_id":"one","value":{"key":"other","value":"draft"}}`)
	const room = "namespace=user.line1&key=reading"
	const alarm = "namespace=business&key=hot"
	const report = "namespace=web&key=report"
	reading := waitVariableReadback(t, s, room, "9007199254740993")
	alert := waitVariableReadback(t, s, alarm, "true")
	detail := waitVariableReadback(t, s, report, `{"key":"other","value":"draft"}`)
	if reading.Revision != 1 || alert.Revision != 2 || detail.Revision != 3 || reading.Type != automation.VariableNumber {
		t.Fatal("alias-specific duplicate rejection, typing or ordering failed")
	}
	waitVariableReadback(t, s, "namespace=web&key=other", "")
	if err := broker.SetDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if extra, err := broker.AcceptTCP(); err == nil {
		extra.Close()
		t.Fatal("paused client opened a connection")
	} else if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(err)
	}
	workflow, err := s.workflowForEditor()
	if err != nil || len(workflow.History()) != 3 || workflow.PendingCount() != 0 {
		t.Fatal("direct commands did not use the workflow admission and history budget", err)
	}
	var stats workflowMetricsView
	if err := json.Unmarshal(api(t, s, "workflow?view=metrics", nil, http.StatusOK), &stats); err != nil || stats.Dedup.Scoped != 3 || stats.Dedup.Retained != 3 ||
		len(stats.Groups) != 1 || stats.Groups[0].NotRun["duplicate"] != 1 || stats.MQTTDrops != (mqttclient.InputDrops{Malformed: 2}) {
		t.Fatal("direct input observations missing", err)
	}
	for _, entry := range workflow.History() {
		if entry.NodeID != "set_variable" || entry.Origin != "mqtt" || !entry.Success || entry.EventID != "one" {
			t.Fatal("direct message invoked a different action")
		}
	}
	waitVariableReadback(t, s, alarm, "")
	stop()
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	// The client may emit a two byte MQTT DISCONNECT before closing TCP.
	if n, err := io.Copy(io.Discard, io.LimitReader(conn, 3)); err != nil || n > 2 {
		t.Fatal("MQTT transport remained open", err)
	}
	restarted, err := Listen(s.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	conn, _ = startVariableSubscriber(t, restarted, broker, "web:report")
	sendVariablePacket(t, conn, "room", `{"event_id":"new","value":1}`)
	sendVariablePacket(t, conn, "alarm", `{"event_id":"new","value":true}`)
	sendVariablePacket(t, conn, "report", `{"event_id":"new","value":{}}`)
	waitVariableReadback(t, restarted, report, "{}")
	if restored := waitVariableReadback(t, restarted, room, "9007199254740993"); restored.Revision != reading.Revision || !restored.ExpiresAt.Equal(reading.ExpiresAt) {
		t.Fatal("revoked grant modified persisted variable or extended its lifetime")
	}
	waitVariableReadback(t, restarted, alarm, "")
}

func TestMQTTVariableTwoBrokersAndLostUpdateRetry(t *testing.T) {
	s, primary, cfg := variableInputFixture(t)
	secondary, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = secondary.Close() })
	cfg.VariablePersistence = new(false)
	cfg.MQTT.WorkflowRate = 0
	// The clients independently restart their event counter at 1. Both
	// subscribe to the same topic name on distinct loopback brokers.
	other := &cfg.MQTTClients[0]
	other.Disabled = false
	other.Broker = "tcp://" + secondary.Addr().String()
	other.TopicPrefix = cfg.MQTT.TopicPrefix
	other.VariableInputs[0].Type = "number"
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	first, _ := startVariableSubscriber(t, s, primary, "user.line1:reading", "business:summary")
	second := connectWorkflowClient(t, secondary, "edge/variable/room/set")
	clients := []*net.TCPConn{first, second}
	keys := []string{"namespace=user.line1&key=reading", "namespace=business&key=summary"}
	for i, conn := range clients {
		sendVariablePacket(t, conn, "room", `{"event_id":"1","value":1}`)
		sendVariablePacket(t, conn, "room", `{"event_id":"2","value":2}`)
		sendVariablePacket(t, conn, "room", `{"event_id":"3","value":999}`)
		if sample := waitVariableReadback(t, s, keys[i], "2"); sample.Revision != uint64(2*i+2) {
			t.Fatal("two clients did not receive separate rate and deduplication windows")
		}
	}
	// Re-send a previously accepted sample and the previously rate-limited
	// sample after the transport window closes. Only the latter can commit.
	time.Sleep(1100 * time.Millisecond)
	for i, conn := range clients {
		sendVariablePacket(t, conn, "room", `{"event_id":"1","value":0}`)
		sendVariablePacket(t, conn, "room", `{"event_id":"3","value":3}`)
		if sample := waitVariableReadback(t, s, keys[i], "3"); sample.Revision != uint64(5+i) {
			t.Fatal("rate rejection consumed an event ID or a duplicate was applied")
		}
	}
	var usage workflowMetricsView
	if err := json.Unmarshal(api(t, s, "workflow?view=metrics", nil, http.StatusOK), &usage); err != nil || usage.MQTTDrops != (mqttclient.InputDrops{RateLimited: 2}) {
		t.Fatal("transport rejections missing from metrics", err)
	}
	if usage.Runs != 6 || usage.Dedup.Scoped != 6 || len(usage.Groups) != 1 || usage.Groups[0].NotRun["duplicate"] != 2 {
		t.Fatal("incorrect admission counts for independent brokers")
	}
}

func TestMQTTVariableBoundedQueueShutdown(t *testing.T) {
	_, broker, cfg := variableInputFixture(t)
	started := make(chan struct{}, 1)
	client, err := mqttclient.StartWithWorkflow(t.Context(), cfg.MQTT, func(string, string, []byte) error {
		t.Error("variable input reached the overlay handler")
		return nil
	}, nil, nil, func(ctx context.Context, m mqttclient.WorkflowMessage) error {
		if m.ID != "first" {
			t.Error("shutdown started queued work")
			return nil
		}
		started <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	})
	if err != nil || client == nil {
		t.Fatal("failed to start test subscriber", err)
	}
	closeClient := sync.OnceFunc(client.Close)
	t.Cleanup(closeClient)
	conn := connectWorkflowClient(t, broker, "edge/variable/room/set", "edge/variable/alarm/set", "edge/variable/report/set")
	sendVariablePacket(t, conn, "room", `{"event_id":"first","value":1}`)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not consume the first message")
	}
	for i := range 17 {
		sendVariablePacket(t, conn, "room", `{"event_id":"`+strconv.Itoa(i)+`","value":2}`)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		var drops mqttclient.InputDrops
		client.AddInputDrops(&drops)
		if drops == (mqttclient.InputDrops{QueueFull: 1}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expected one drop at the 16-message queue limit", drops)
		}
		time.Sleep(time.Millisecond)
	}
	closeClient()
	if _, ok := readWorkflowPublishPacket(t, conn).(*packets.DisconnectPacket); !ok {
		t.Fatal("MQTT worker did not release the blocked connection")
	}
}

func TestMQTTVariableDirectPermissionsAndConcurrentWriters(t *testing.T) {
	s := testEditor(t)
	s.accounts = []monitorAccount{
		{ID: "relay", Role: "integration", Write: []string{"business:room"}},
		{ID: "reader", Role: "integration", Read: []string{"business:room"}},
		{ID: "wrong", Role: "integration", Write: []string{"web:room", "business:room2"}},
		{ID: "viewer", Role: "viewer", Streams: []string{"cam"}},
	}
	input := config.MQTTVariableInput{ID: "room", Namespace: "business", Key: "room", Type: "number", TTLSeconds: 60}
	message := mqttclient.WorkflowMessage{ID: "sample", AccountID: "relay", Variable: &input, VariableScope: "site", Payload: []byte("37")}
	for _, id := range []string{"", "missing", "reader", "wrong", "viewer"} {
		bad := message
		bad.AccountID = id
		if err := s.mqttWorkflowInput(t.Context(), bad); !errors.Is(err, automation.ErrVariablePermission) {
			t.Fatal("unauthorized variable write", err)
		}
	}
	bad := message
	bad.GraphID = "scene"
	if err := s.mqttWorkflowInput(t.Context(), bad); !errors.Is(err, automation.ErrVariablePermission) {
		t.Fatal("mixed workflow and direct message accepted", err)
	}
	bad = message
	bad.Payload = []byte(`"not a number"`)
	if err := s.mqttWorkflowInput(t.Context(), bad); !errors.Is(err, errWorkflowActionFailed) {
		t.Fatal("variable type was not enforced", err)
	}
	if err := s.mqttWorkflowInput(t.Context(), message); !errors.Is(err, automation.ErrWorkflowDuplicate) {
		t.Fatal("failed accepted event ID was allowed to run twice", err)
	}
	message.ID = "same"
	if err := s.mqttWorkflowInput(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	var revision uint64
	graph := workflowScheduleExample()
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, http.StatusOK)
	response := httptest.NewRecorder()
	s.ServeHTTP(response, workflowInputRequest(s, `{"event_id":"same","node_id":"graph.sensor","payload":{"trigger":"live"}}`))
	if response.Code != http.StatusOK {
		t.Fatal("direct event blocked a workflow using the same event ID", response.Code)
	}
	if err := s.mqttWorkflowInput(t.Context(), mqttclient.WorkflowMessage{ID: "same", GraphID: "sensor", Payload: []byte(`{"trigger":"other"}`)}); !errors.Is(err, automation.ErrWorkflowDuplicate) {
		t.Fatal("graph did not share HTTP deduplication", err)
	}
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	const workers = 12
	var writers sync.WaitGroup
	start := make(chan struct{})
	for i := range workers {
		writers.Go(func() {
			<-start
			if i%2 == 0 {
				write := message
				write.ID = "race"
				err := s.mqttWorkflowInput(t.Context(), write)
				if err != nil && !errors.Is(err, automation.ErrWorkflowDuplicate) {
					t.Error("unexpected direct admission result", err)
				}
				return
			}
			cmd := `{"operation":"set","namespace":"business","key":"room","type":"number","ttl_seconds":60,"value":` + strconv.Itoa(i) + "}"
			out := httptest.NewRecorder()
			s.ServeHTTP(out, variableRequest(s, http.MethodPost, "/api/variables", cmd))
			if out.Code != http.StatusOK {
				t.Error("concurrent editor write failed", out.Code)
			}
		})
	}
	close(start)
	writers.Wait()
	history, err := store.History(variablePrincipal, "business", 0)
	if err != nil || len(history) != 2+workers/2 {
		t.Fatal("lost or duplicated concurrent mutation", len(history), err)
	}
	for i, change := range history {
		if i != 0 && change.Revision <= history[i-1].Revision {
			t.Fatal("mutation order is not strictly increasing")
		}
	}
}

func TestMQTTVariableConfigRoundTrip(t *testing.T) {
	s, _, cfg := variableInputFixture(t)
	doc := current(t, s)
	doc.Config.MQTT.VariableInputs = nil
	doc.Config.MQTTClients[0].VariableInputs = nil
	api(t, s, "save", &doc, http.StatusOK)
	doc = current(t, s)
	if !slices.Equal(doc.Config.MQTT.VariableInputs, cfg.MQTT.VariableInputs) || !slices.Equal(doc.Config.MQTTClients[0].VariableInputs, cfg.MQTTClients[0].VariableInputs) {
		t.Fatal("an unrelated save by an older client cleared direct inputs")
	}
	template := api(t, s, "export", &doc, http.StatusOK)
	if bytes.Contains(template, []byte(cfg.MQTT.Broker)) || !bytes.Contains(template, []byte("variable_inputs:")) {
		t.Fatal("incorrect MQTT template redaction")
	}
	data := api(t, s, "bundle/export", nil, http.StatusOK)
	request := localRequest(s, "/api/bundle/import?mode=save", data)
	request.Header.Set("Content-Type", "application/zip")
	request.Header.Set("X-Config-Revision", current(t, s).Revision)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, request)
	if w.Code != http.StatusOK {
		t.Fatal("restore failed", w.Code)
	}
	loaded := current(t, s).Config
	if !slices.Equal(loaded.MQTT.VariableInputs, cfg.MQTT.VariableInputs) || len(loaded.MQTTClients) != 1 ||
		!slices.Equal(loaded.MQTTClients[0].VariableInputs, cfg.MQTTClients[0].VariableInputs) || !loaded.MQTTClients[0].Disabled ||
		loaded.MQTT.Broker != "${MQTT_BROKER}" || loaded.MQTTClients[0].Broker != "${MQTT_1_BROKER}" || loaded.MQTT.WorkflowAccount != "relay" {
		t.Fatal("primary/secondary MQTT input or reference lost in export/import")
	}
	// Send the exact JSON shape emitted by the browser after removing the
	// last input. Go's omitempty would turn [] into the legacy omission.
	var body map[string]any
	if err := json.Unmarshal(api(t, s, "config", nil, http.StatusOK), &body); err != nil {
		t.Fatal(err)
	}
	client := body["config"].(map[string]any)["mqtt_clients"].([]any)[0].(map[string]any)
	client["workflow_ids"] = []string{"existing"}
	client["variable_inputs"] = []config.MQTTVariableInput{}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	s.ServeHTTP(w, localRequest(s, "/api/save", encoded))
	after := current(t, s).Config
	if w.Code != http.StatusOK || len(after.MQTTClients[0].VariableInputs) != 0 || !slices.Equal(after.MQTT.VariableInputs, cfg.MQTT.VariableInputs) {
		t.Fatal("explicit removal must clear only the selected client's direct routes", w.Code)
	}
}

// Benchmark the destination check, scheduler and in-memory commit while
// keeping 3000 recent IDs, with one expiry per new message in steady state.
func BenchmarkMQTTVariableInput(b *testing.B) {
	now := time.Now()
	w, err := automation.NewWorkflow(automation.WorkflowLimits{
		MaxNodes: 1, MaxHistory: 128, MaxConcurrency: 1, MaxAttempts: 1,
		MaxPayloadBytes: workflowRequestLimit, DedupWindow: 10 * time.Minute,
	}, func() time.Time { return now })
	if err != nil {
		b.Fatal(err)
	}
	if err := w.AddNode(automation.WorkflowNode{ID: "set_variable", Action: "set_variable", Timeout: 2 * time.Second, Attempts: 1}); err != nil {
		b.Fatal(err)
	}
	s := &Server{workflow: w, accounts: []monitorAccount{{ID: "relay", Role: "integration", Write: []string{"business:room"}}}}
	message := mqttclient.WorkflowMessage{
		AccountID: "relay", VariableScope: strings.Repeat("s", 32), Payload: []byte("23.5"),
		Variable: &config.MQTTVariableInput{ID: "room", Namespace: "business", Key: "room", Type: "number", TTLSeconds: 60},
	}
	var ids [3000]string
	write := func(id string) {
		now = now.Add(200 * time.Millisecond)
		message.ID = id
		if err := s.mqttWorkflowInput(b.Context(), message); err != nil {
			b.Fatal(err)
		}
	}
	for i := range ids {
		ids[i] = "sensor-" + strconv.Itoa(i)
		write(ids[i])
	}
	b.ReportAllocs()
	i := 0
	for b.Loop() {
		write(ids[i])
		i = (i + 1) % len(ids)
	}
}

func TestMQTTVariableBrowser(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_TEST_MQTT_VARIABLE_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_TEST_MQTT_VARIABLE_BROWSER=1 for Chrome integration")
	}
	s, broker, _ := variableInputFixture(t)
	conn, _ := startVariableSubscriber(t, s, broker, "user.line1:reading")
	sendVariablePacket(t, conn, "room", `{"event_id":"browser","value":0,"action":"other"}`)
	sendVariablePacket(t, conn, "room", `{"event_id":"browser","value":9007199254740993}`)
	waitVariableReadback(t, s, "namespace=user.line1&key=reading", "9007199254740993")
	// Run the browser against a real reconnect, including the dedup window.
	conn.Close()
	conn = connectWorkflowClient(t, broker, "edge/variable/room/set", "edge/variable/alarm/set", "edge/variable/report/set")
	sendVariablePacket(t, conn, "room", `{"event_id":"browser","value":0}`)
	out := os.Getenv("STREAMBRIDGE_TEST_ARTIFACTS")
	if out == "" {
		out = t.TempDir()
	} else if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "../../scripts/mqtt-variable-smoke.cjs")
	cmd.Env = append(os.Environ(), "STREAMBRIDGE_TEST_MQTT_URL="+s.Address(), "STREAMBRIDGE_TEST_MQTT_CODE="+s.Code(), "STREAMBRIDGE_TEST_MQTT_OUT="+out)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("MQTT direct input browser: %v\n%s", err, strings.ReplaceAll(string(output), s.Code(), "[redacted]"))
	}
}
