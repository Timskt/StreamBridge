package editor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
)

func TestDirectorEndpointRequiresAuthenticationAndSameOrigin(t *testing.T) {
	s := testEditor(t)
	s.gateway = &app.Gateway{}
	const body = "{\"source\":\"test-camera\",\"filter\":\"main\",\"action\":\"status\"}"
	for _, test := range []struct {
		name   string
		change func(*http.Request)
		want   int
	}{
		{"unavailable rendition", func(r *http.Request) {}, http.StatusConflict},
		{"authorization", func(r *http.Request) { r.Header.Del("Authorization") }, http.StatusUnauthorized},
		{"missing origin", func(r *http.Request) { r.Header.Del("Origin") }, http.StatusForbidden},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "http://foreign.example") }, http.StatusForbidden},
		{"content type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := localRequest(s, "/api/director", []byte(body))
			test.change(r)
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != test.want || w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "test-camera") || strings.Contains(w.Body.String(), s.code) {
				t.Fatalf("director status %d, want %d with no-store and no reflection, body %s", w.Code, test.want, w.Body.String())
			}
		})
	}
	if app.Lite {
		return
	}
	for _, body := range []string{"{} {}", "{\"unknown\":true}", "{\"ttl_seconds\":1.5}", "{" + strings.Repeat(" ", 4096) + "}"} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/director", []byte(body)))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("malformed scene command returned %d", w.Code)
		}
	}
}

func TestDirectorAPIAppliesConfiguredSceneAndCancel(t *testing.T) {
	if app.Lite {
		t.Skip("scene processing requires the standard edition")
	}
	s := testEditor(t)
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := yaml.Marshal(config.Config{RTSPListen: address, LogLevel: "error", Filters: []config.Filter{
		{ID: "main", DirectorScenes: []config.DirectorScene{{ID: "alert", Audio: "mute", Layers: []config.FilterLayer{{Type: "mask", FullFrame: true}}}}},
	}, Sources: []config.Source{{ID: "cam", URL: "rtsp://127.0.0.1:1/input", OnDemand: true, RTSPOutputs: []config.RTSPOutput{{Path: "/cam", Filter: "main", Username: "local", Password: "synthetic"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- app.RunWithOptions(ctx, cfg, "test", app.Options{Serve: func(ctx context.Context, g *app.Gateway) error {
			s.gateway = g
			s.snapshot = g.Monitor.Current
			close(ready)
			<-ctx.Done()
			return nil
		}})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-time.After(5 * time.Second):
		t.Fatal("scene test gateway startup timed out")
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("scene test gateway did not stop")
		}
	})
	invoke := func(command app.DirectorCommand, want int) app.DirectorStatus {
		t.Helper()
		body, err := json.Marshal(command)
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		s.ServeHTTP(response, localRequest(s, "/api/director", body))
		if response.Code != want {
			t.Fatalf("scene response %d, want %d, body %s", response.Code, want, response.Body.String())
		}
		var result struct{ Current app.DirectorStatus }
		if want == 200 && json.Unmarshal(response.Body.Bytes(), &result) != nil {
			t.Fatal("invalid scene response")
		}
		return result.Current
	}
	trigger := app.DirectorCommand{Source: "cam", Filter: "main", Action: "trigger", ID: "event", Scene: "alert", Mode: string(automation.DirectorInsert), TTLSeconds: 10}
	current := invoke(trigger, http.StatusOK)
	if current.Scene != "alert" || current.Activation != "event" || len(current.Active) != 1 || !current.Configured {
		t.Fatalf("scene did not activate %+v", current)
	}
	current = invoke(trigger, http.StatusOK)
	if len(current.Active) != 1 {
		t.Fatal("idempotent trigger duplicated action")
	}
	invoke(app.DirectorCommand{Source: "cam", Filter: "main", Action: "renew", ID: "event", TTLSeconds: 20}, http.StatusOK)
	current = invoke(app.DirectorCommand{Source: "cam", Filter: "main", Action: "cancel", ID: "event"}, http.StatusOK)
	if current.Scene != "" || len(current.Active) != 0 || len(current.Events) < 3 {
		t.Fatalf("scene did not cancel or record bounded events %+v", current)
	}

	// Exercise the same scene through the authenticated workflow ingress.
	account := monitorAccount{ID: "relay", Code: rand.Text(), Role: "integration", Workflows: []string{"sensor"}, Scenes: []string{"cam/main/alert/insert"}}
	accounts, err := json.Marshal([]monitorAccount{account})
	if err != nil || s.ConfigureAccounts(string(accounts)) != nil {
		t.Fatal("configure relay")
	}
	trigger.ID = "relay-event"
	payload, err := json.Marshal(trigger)
	if err != nil {
		t.Fatal(err)
	}
	graph := workflowScheduleExample()
	graph.Nodes[0] = automation.GraphNode{ID: graph.Entry, Action: "director_scene", Payload: payload}
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Graph: &graph, Revision: &revision}, 200)
	send := func(path string, body []byte, want int) {
		t.Helper()
		request := localRequest(s, path, body)
		request.Header.Set("Authorization", "Bearer "+account.Code)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s returned %d, want %d", path, response.Code, want)
		}
	}
	send("/api/director", payload, http.StatusForbidden)
	send("/api/workflow/input", []byte(`{"node_id":"graph.sensor","event_id":"event-1"}`), http.StatusOK)
	current = invoke(app.DirectorCommand{Source: "cam", Filter: "main", Action: "status"}, http.StatusOK)
	if current.Scene != "alert" || current.Activation != trigger.ID {
		t.Fatal("integration trigger did not activate configured scene")
	}
}
