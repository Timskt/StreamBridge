package webhook

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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

func TestRetryPreservesSignedEventAndCounters(t *testing.T) {
	type delivery struct{ body, id, signature string }
	attempts := make(chan delivery, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		attempts <- delivery{string(body), r.Header.Get("X-StreamBridge-Event-ID"), r.Header.Get("X-StreamBridge-Signature")}
		if len(attempts) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := New(t.Context(), config.WebhookConfig{Endpoint: server.URL, TimeoutSeconds: 2, QueueSize: 1, Secret: t.Name(), MaxRetries: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	client.Notify(status.Alert{Source: "camera", Reason: "input_stalled"})
	deadline := time.Now().Add(4 * time.Second)
	for client.Snapshot().Sent == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := client.Snapshot(); got.Sent != 1 || got.Retried != 1 || got.Failed != 0 || len(attempts) != 2 {
		t.Fatalf("delivery state %+v", got)
	}
	recent := client.Snapshot().Recent
	if len(recent) != 1 || recent[0].Outcome != "sent" || recent[0].Attempts != 2 || recent[0].HTTPStatus != 204 || recent[0].ElapsedMS < 500 {
		t.Fatalf("unexpected retry receipt: %+v", recent)
	}
	first, second := <-attempts, <-attempts
	if first != second || len(first.id) != 64 || first.signature == "" {
		t.Fatal("event or signature changed during retry")
	}
}

func TestRetryExhaustionAndShutdown(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		name := "exhausted"
		if cancel {
			name = "cancel"
		}
		t.Run(name, func(t *testing.T) {
			requests := make(chan struct{}, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if cancel {
					w.Header().Set("Retry-After", "30")
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				requests <- struct{}{}
			}))
			defer server.Close()
			client, err := New(t.Context(), config.WebhookConfig{Endpoint: server.URL, TimeoutSeconds: 2, QueueSize: 1, MaxRetries: 1})
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			client.Notify(status.Alert{Source: "camera"})
			select {
			case <-requests:
			case <-time.After(2 * time.Second):
				t.Fatal("first delivery timed out")
			}
			if cancel {
				client.cancel()
				select {
				case <-client.done:
				case <-time.After(time.Second):
					t.Fatal("shutdown did not interrupt delivery")
				}
				if got := client.Snapshot(); got.Failed != 0 || got.Retried != 0 || got.Sent != 0 || len(got.Recent) != 0 || len(requests) != 0 {
					t.Fatalf("unexpected delivery after cancellation: %+v", got)
				}
				return
			}
			deadline := time.Now().Add(3 * time.Second)
			for client.Snapshot().Failed == 0 && time.Now().Before(deadline) {
				time.Sleep(10 * time.Millisecond)
			}
			if got := client.Snapshot(); got.Failed != 1 || got.Retried != 1 || got.Sent != 0 || len(requests) != 1 {
				t.Fatalf("unexpected retry count: %+v", got)
			}
		})
	}
}

func TestBoundedDeliveryReceipts(t *testing.T) {
	client := &Client{endpoint: "sensitive-endpoint", secret: "sensitive-key"}
	for i := range 20 {
		client.finish(time.Now(), 1, "sent", 200+i, "")
	}
	client.finish(time.Now(), 3, "http_status", 503, "")
	snapshot := client.Snapshot()
	if len(snapshot.Recent) != 16 || snapshot.Sent != 20 || snapshot.Failed != 1 {
		t.Fatalf("incorrect retained results: %+v", snapshot)
	}
	first := snapshot.Recent[0]
	if first.Outcome != "http_status" || first.HTTPStatus != 503 || first.Attempts != 3 || first.FinishedMS <= 0 {
		t.Fatalf("incorrect latest result: %+v", first)
	}
	for i, receipt := range snapshot.Recent[1:] {
		if receipt.HTTPStatus != 219-i {
			t.Fatal("out of order after wrap")
		}
	}
	data, err := json.Marshal(snapshot)
	if err != nil || strings.Contains(string(data), "sensitive-") {
		t.Fatal("unsafe delivery report")
	}
	snapshot.Recent[0].HTTPStatus = 0
	if client.Snapshot().Recent[0].HTTPStatus != 503 {
		t.Fatal("snapshot aliases live ring")
	}
}

func TestWebhookRetryPolicy(t *testing.T) {
	for _, code := range []int{301, 400, 401, 403, 404, 501} {
		if _, ok := retryDelay(code, "", 0); ok {
			t.Fatalf("retry of HTTP %d", code)
		}
	}
	for _, code := range []int{0, 408, 429, 500, 502, 503, 504} {
		if d, ok := retryDelay(code, "", 2); !ok || d != 2*time.Second {
			t.Fatalf("incorrect delay for %d", code)
		}
	}
	if d, ok := retryDelay(429, "12", 0); !ok || d != 12*time.Second {
		t.Fatal("server retry delay ignored")
	}
	for _, invalid := range []string{"31", "-1", "invalid"} {
		if _, ok := retryDelay(429, invalid, 0); ok {
			t.Fatal("accepted invalid or excessive retry delay")
		}
	}
	for _, count := range []int{-1, 4} {
		if config.ValidateWebhook(config.WebhookConfig{Endpoint: "https://alerts.invalid/", QueueSize: 1, TimeoutSeconds: 1, MaxRetries: count}) == nil {
			t.Fatal("invalid retry count accepted")
		}
	}
}
