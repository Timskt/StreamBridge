package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

func TestSignsAndSendsOnlyAlertIdentity(t *testing.T) {
	received := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mac := hmac.New(sha256.New, []byte("local-test-key"))
		_, _ = mac.Write(body)
		if got := r.Header.Get("X-StreamBridge-Signature"); got != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
			t.Errorf("invalid signature")
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("wrong content type")
		}
		received <- string(body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := New(t.Context(), config.WebhookConfig{Endpoint: server.URL, Secret: "local-test-key", TimeoutSeconds: 1, QueueSize: 2})
	if err != nil {
		t.Fatal(err)
	}
	client.Notify(status.Alert{Source: "camera-1", Target: "gb-1", Device: "device-1", Reason: "input_stalled"})
	select {
	case body := <-received:
		if !strings.Contains(body, "input_stalled") || !strings.Contains(body, "camera-1") {
			t.Fatal("missing alert identity")
		}
		for _, secret := range []string{"private-password", "rtsp://", "token="} {
			if strings.Contains(body, secret) {
				t.Fatal("webhook payload disclosed input credentials")
			}
		}
	case <-time.After(time.Second):
		t.Fatal("webhook delivery timed out")
	}
	client.Close()
}

func TestRejectRedirectAndBoundQueue(t *testing.T) {
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1/collect", http.StatusTemporaryRedirect)
	}))
	defer redirect.Close()
	client, err := New(t.Context(), config.WebhookConfig{Endpoint: redirect.URL, TimeoutSeconds: 1, QueueSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		client.Notify(status.Alert{Source: "camera", Reason: "packet_loss"})
	}
	client.Close()
}

func TestDeliveryFailuresAndQueueDropsAreObservable(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client, err := New(t.Context(), config.WebhookConfig{Endpoint: server.URL, TimeoutSeconds: 2, QueueSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	client.Notify(status.Alert{Source: "camera", Reason: "input_stalled"})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("webhook delivery did not reach fake endpoint")
	}
	client.Notify(status.Alert{Source: "camera", Reason: "queue_overflow"})
	client.Notify(status.Alert{Source: "camera", Reason: "packet_loss"})
	if got := client.Snapshot(); got.Pending != 1 || got.Dropped != 1 || got.Capacity != 1 {
		t.Fatalf("queue state is not observable: %+v", got)
	}
	close(release)
	deadline := time.Now().Add(2 * time.Second)
	for client.Snapshot().Failed < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	client.Close()
	if got := client.Snapshot(); got.Failed != 2 || got.Dropped != 1 || got.Sent != 0 {
		t.Fatalf("delivery failure counters are incorrect: %+v", got)
	}
}
