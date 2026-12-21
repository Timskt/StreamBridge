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
