package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/gb28181"
	"streambridge/internal/status"
	"streambridge/internal/webhook"
)

func TestSampleNotifiesWebhookOncePerAlertTransition(t *testing.T) {
	alerts := make(chan status.Alert, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event struct {
			Alert status.Alert `json:"alert"`
		}
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
			t.Errorf("decode webhook event: %v", err)
			return
		}
		alerts <- event.Alert
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := webhook.New(t.Context(), config.WebhookConfig{Endpoint: server.URL, TimeoutSeconds: 1, QueueSize: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	manager := gb28181.NewLocalManager(nil)
	source := status.Source{ID: "camera", State: "streaming", LastFrameSeconds: 0}
	manager.AddSourceStatus("camera", func() status.Source { return source })
	gateway := &Gateway{
		manager:    manager,
		Monitor:    status.NewMonitor(time.Now(), 5, nil),
		lastAlerts: make(map[status.Alert]struct{}),
		webhook:    client,
	}
	gateway.sample()
	assertNoWebhookAlert(t, alerts)

	source.LastFrameSeconds = 5
	gateway.sample()
	if alert := receiveWebhookAlert(t, alerts); alert.Reason != "input_stalled" || alert.Source != "camera" {
		t.Fatalf("unexpected alert on transition to stalled: %+v", alert)
	}
	gateway.sample()
	assertNoWebhookAlert(t, alerts)

	source.LastFrameSeconds = 0
	gateway.sample()
	source.LastFrameSeconds = 5
	gateway.sample()
	if alert := receiveWebhookAlert(t, alerts); alert.Reason != "input_stalled" || alert.Source != "camera" {
		t.Fatalf("expected a new alert after clear and re-entry, got %+v", alert)
	}
}

func receiveWebhookAlert(t *testing.T, alerts <-chan status.Alert) status.Alert {
	t.Helper()
	select {
	case alert := <-alerts:
		return alert
	case <-time.After(time.Second):
		t.Fatal("webhook alert was not delivered")
		return status.Alert{}
	}
}

func assertNoWebhookAlert(t *testing.T, alerts <-chan status.Alert) {
	t.Helper()
	select {
	case alert := <-alerts:
		t.Fatalf("unexpected duplicate webhook alert: %+v", alert)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestWebhookSlowReceiverIsolation(t *testing.T) {
	started, release := make(chan struct{}, 1), make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	}))
	defer slow.Close()
	defer close(release)
	alerts := make(chan status.Alert, 4)
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e struct{ Alert status.Alert }
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
			return
		}
		alerts <- e.Alert
	}))
	defer fast.Close()
	manager := gb28181.NewLocalManager(nil)
	source := status.Source{ID: "camera", State: "streaming"}
	manager.AddSourceStatus("camera", func() status.Source { return source })
	cfg := &config.Config{Webhooks: []config.WebhookConfig{
		{Endpoint: slow.URL, TimeoutSeconds: 10, QueueSize: 1},
		{Endpoint: fast.URL, TimeoutSeconds: 10, QueueSize: 1},
	}}
	g := &Gateway{cfg: cfg, manager: manager, Monitor: status.NewMonitor(time.Now(), 5, nil)}
	for _, receiver := range cfg.Webhooks {
		client, err := webhook.New(t.Context(), receiver)
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		g.webhooks = append(g.webhooks, client)
	}
	for i := 0; i < 3; i++ {
		source.LastFrameSeconds = 0
		g.sample()
		source.LastFrameSeconds = 5
		g.sample()
		g.sample()
		if i == 0 {
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("slow receiver did not start")
			}
		}
		if receiveWebhookAlert(t, alerts).Reason != "input_stalled" {
			t.Fatal("fast receiver missed a transition")
		}
	}
	assertNoWebhookAlert(t, alerts)
	results := g.WebhookStatuses()
	if len(results) != 2 || results[0].Dropped != 1 || results[0].Pending != 1 || results[1].Dropped != 0 {
		t.Fatalf("queues not isolated: %+v", results)
	}
}

func TestWebhookDisabledReceiverKeepsSlot(t *testing.T) {
	alerts := make(chan status.Alert, 1)
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var event struct{ Alert status.Alert }
		if err := json.NewDecoder(r.Body).Decode(&event); err != nil {
			t.Error(err)
			return
		}
		alerts <- event.Alert
		w.WriteHeader(http.StatusNoContent)
	}))
	defer fast.Close()
	paused := make(chan struct{}, 2)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		paused <- struct{}{}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer slow.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := (&config.Config{LogLevel: "warn",
		Webhook:  config.WebhookConfig{Endpoint: slow.URL, Disabled: true},
		Webhooks: []config.WebhookConfig{{Endpoint: slow.URL, Disabled: true}, {Endpoint: fast.URL}},
	}).WithDefaults()
	g := &Gateway{ctx: ctx, level: new(slog.LevelVar), Monitor: status.NewMonitor(time.Now(), 5, nil)}
	if err := g.configure(&cfg); err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, client := range g.webhooks {
			client.Close()
		}
	}()
	if !g.WebhookEnabled() || !g.WebhookStatus().Disabled || g.webhook != nil || len(g.webhooks) != 2 || g.webhooks[0] != nil {
		t.Fatal("paused receivers created consumers or shifted slots")
	}
	results := g.WebhookStatuses()
	if len(results) != 2 || !results[0].Disabled || results[0].Capacity != 0 || results[1].Disabled || results[1].Capacity != 64 {
		t.Fatalf("wrong receiver snapshot: %+v", results)
	}
	g.manager.AddSourceStatus("camera", func() status.Source {
		return status.Source{ID: "camera", State: "streaming", LastFrameSeconds: 5}
	})
	g.sample()
	if alert := receiveWebhookAlert(t, alerts); alert.Reason != "input_stalled" {
		t.Fatalf("enabled receiver got unexpected alert: %+v", alert)
	}
	select {
	case <-paused:
		t.Fatal("disabled receiver got an alert")
	case <-time.After(100 * time.Millisecond):
	}
}
