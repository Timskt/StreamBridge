//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestMQTTRecoveryGateway(t *testing.T) {
	s, primary, cfg := variableInputFixture(t)
	cfg.VariablePersistence = new(false)
	cfg.MQTT.Username, cfg.MQTT.Password = rand.Text(), rand.Text()
	addr := primary.Addr().(*net.TCPAddr)
	secondary, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: addr.IP})
	if err != nil {
		t.Fatal(err)
	}
	defer secondary.Close()
	other := config.MQTTConfig{ClientID: "auxiliary", Broker: "tcp://" + secondary.Addr().String(), TopicPrefix: "auxiliary", KeepAliveSeconds: 60}
	cfg.MQTTClients = append(cfg.MQTTClients, other)
	if err := os.WriteFile(s.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	conn, stop := startVariableSubscriber(t, s, primary, "business:hot", "user.line1:reading")
	aux := connectWorkflowClient(t, secondary, "auxiliary/+/+")
	read := func(state string) workflowMetricsView {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			raw := api(t, s, "workflow?view=metrics", nil, http.StatusOK)
			for _, marker := range []string{cfg.MQTT.Username, cfg.MQTT.Password, s.Code(), "127.0.0.1", "tcp://", "meter", "relay", "auxiliary", "standby", "edge/", "event_id", "payload"} {
				if bytes.Contains(raw, []byte(marker)) {
					t.Fatal("connection status exposed private data")
				}
			}
			var view workflowMetricsView
			if err := json.Unmarshal(raw, &view); err != nil || len(view.MQTTClients) != 3 {
				t.Fatal("missing slots", err)
			}
			clients := view.MQTTClients
			if clients[0].Slot != 0 || clients[1].Slot != 1 || clients[1].State != "paused" || clients[1].Attempts != 0 || clients[2].Slot != 2 {
				t.Fatal("paused slot shifted active clients")
			}
			if clients[0].State == state && clients[2].State == "ready" && clients[2].Attempts == 1 {
				return view
			}
			if time.Now().After(deadline) {
				t.Fatal("unexpected connection status", clients)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	if read("ready").MQTTClients[0].Attempts != 1 {
		t.Fatal("expected initial subscriber")
	}
	sendVariablePacket(t, conn, "alarm", `{"event_id":"private-alarm","value":true}`)
	waitVariableReadback(t, s, "namespace=business&key=hot", "true")
	primary.Close()
	conn.Close()
	failed := read("backoff").MQTTClients[0]
	if failed.Disconnects != 1 || failed.ConnectFailures != 1 || failed.Reconnects != 0 || failed.LastFailure != "connect" || failed.NextRetryMS <= failed.LastFailureMS || failed.LastDisconnectMS == 0 {
		t.Fatal("outage not attributed to primary", failed)
	}
	primary, err = net.ListenTCP("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer primary.Close()
	conn = connectWorkflowClient(t, primary, "edge/variable/room/set", "edge/variable/alarm/set", "edge/variable/report/set")
	waitVariableReadback(t, s, "namespace=business&key=hot", "")
	sendVariablePacket(t, conn, "alarm", `{"event_id":"private-alarm","value":true}`)
	sendVariablePacket(t, conn, "report", `{"event_id":"private-report","value":{}}`)
	sendVariablePacket(t, conn, "room", `{"event_id":"private-reading","value":11}`)
	waitVariableReadback(t, s, "namespace=user.line1&key=reading", "11")
	waitVariableReadback(t, s, "namespace=business&key=hot", "")
	waitVariableReadback(t, s, "namespace=web&key=report", "")
	view := read("ready")
	recovered := view.MQTTClients[0]
	if recovered.Disconnects != 1 || recovered.ConnectFailures != 1 || recovered.Reconnects != 1 || recovered.Attempts != 3 || recovered.NextRetryMS != 0 || recovered.LastRecoveredMS < failed.NextRetryMS || recovered.RecoveryDurationMS < 1000 {
		t.Fatal("recovered transport counters", recovered)
	}
	if view.Runs != 2 || len(view.Groups) != 1 || view.Groups[0].NotRun["duplicate"] != 1 {
		t.Fatal("reconnect changed authorization, TTL or event deduplication")
	}
	stop()
	for _, c := range []*net.TCPConn{aux, conn} {
		if err := c.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		if n, err := io.Copy(io.Discard, io.LimitReader(c, 3)); err != nil || n > 2 {
			t.Fatal("connection remained open after shutdown")
		}
	}
}
