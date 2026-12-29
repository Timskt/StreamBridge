package app

import (
	"encoding/json"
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
	g := &Gateway{manager: manager, Monitor: status.NewMonitor(time.Now(), 5, nil)}
	for _, url := range []string{slow.URL, fast.URL} {
		client, err := webhook.New(t.Context(), config.WebhookConfig{Endpoint: url, TimeoutSeconds: 10, QueueSize: 1})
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
	if results[0].Dropped != 1 || results[0].Pending != 1 || results[1].Dropped != 0 {
		t.Fatalf("queues not isolated: %+v", results)
	}
}
