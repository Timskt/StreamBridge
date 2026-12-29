package webhook

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

func TestWebhookReplayAfterRestart(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	type request struct{ body, id, signature string }
	got := make(chan request, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		got <- request{string(body), r.Header.Get("X-StreamBridge-Event-ID"), r.Header.Get("X-StreamBridge-Signature")}
		if len(got) == 1 {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(503)
		} else {
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	cfg := config.WebhookConfig{Endpoint: server.URL, Secret: "example-signing-value", QueueSize: 4, TimeoutSeconds: 1}
	first, err := NewWithSpool(t.Context(), cfg, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	first.Notify(status.Alert{Source: "test", Reason: "input_stalled"})
	deadline := time.Now().Add(3 * time.Second)
	for first.Snapshot().Backlog == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	first.Close()
	if s := first.Snapshot(); s.Backlog != 1 || s.Failed != 1 || s.SpoolErrors != 0 {
		t.Fatalf("missing durable failure: %+v", s)
	}
	raw, err := root.ReadFile(first.spool.name)
	if err != nil || bytes.Contains(raw, []byte(cfg.Endpoint)) || bytes.Contains(raw, []byte(cfg.Secret)) {
		t.Fatal("journal missing or contains receiver credentials")
	}
	if _, err = loadSpool(root, 1, cfg.Endpoint+"/changed", cfg.Secret); err == nil {
		t.Fatal("changed receiver accepted previous record")
	}
	changed := cfg
	changed.Secret = "rotated"
	blocked, err := NewWithSpool(t.Context(), changed, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	blocked.Close()
	if state := blocked.Snapshot(); state.Spooling || state.SpoolErrors != 1 || len(got) != 1 {
		t.Fatal("receiver change should disable replay only")
	}
	second, err := NewWithSpool(t.Context(), cfg, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	second.Close()
	if len(got) != 1 || second.Snapshot().Backlog != 1 {
		t.Fatal("restart bypassed Retry-After")
	}
	replay := Client{ctx: t.Context(), endpoint: cfg.Endpoint, secret: cfg.Secret, http: server.Client(), spool: second.spool}
	next := replay.spool.items[0].NotBefore
	if next.Sub(replay.spool.items[0].Time) < 30*time.Second {
		t.Fatal("retry deadline missing from journal")
	}
	replay.replayAt(next.Add(-time.Millisecond))
	if len(got) != 1 {
		t.Fatal("early replay")
	}
	replay.replayAt(next)
	if s := replay.Snapshot(); s.Replayed != 1 || s.Backlog != 0 || s.SpoolErrors != 0 || len(got) != 2 {
		t.Fatalf("replay failed: %+v", s)
	}
	a, b := <-got, <-got
	if a != b || a.id == "" || a.signature == "" {
		t.Fatal("replay changed identity or signature")
	}
	if _, err := root.Stat(first.spool.name); !os.IsNotExist(err) {
		t.Fatal("completed journal still exists")
	}
}

func TestWebhookSpoolBoundAndExpiry(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	s, err := loadSpool(root, 0, "test", "")
	if err != nil {
		t.Fatal(err)
	}
	c := Client{ctx: t.Context(), spool: s}
	for range maxBacklog + 2 {
		c.storeFailure(pendingEvent{event: event{Type: "streambridge.alert", Time: time.Now().Add(-replayTTL)}})
	}
	if state := c.Snapshot(); state.Dropped != 2 || state.Backlog != maxBacklog || state.SpoolErrors != 0 {
		t.Fatal(state)
	}
	c.replayOne()
	if state := c.Snapshot(); state.Backlog != 0 || state.Expired != maxBacklog {
		t.Fatal(state)
	}
	if err := root.WriteFile(s.name, make([]byte, 100), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSpool(root, 0, "test", ""); err == nil {
		t.Fatal("invalid journal accepted")
	}
}

func TestWebhookSpoolHonorsPermanentRejection(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, code := range []int{400, 429} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(code)
		}))
		cfg := config.WebhookConfig{Endpoint: server.URL, QueueSize: 1, TimeoutSeconds: 1}
		c, err := NewWithSpool(t.Context(), cfg, root, 1)
		if err != nil {
			t.Fatal(err)
		}
		c.Notify(status.Alert{Reason: "input_stalled"})
		deadline := time.Now().Add(2 * time.Second)
		for c.Snapshot().Failed == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		c.Close()
		server.Close()
		if s := c.Snapshot(); s.Backlog != 0 || s.Failed != 1 {
			t.Fatal("non-retryable failure queued for replay")
		}
	}
}

func TestWebhookSpoolDirtyRemovalAndReadyOrder(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var received string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		received = string(data)
		w.WriteHeader(204)
	}))
	defer server.Close()
	s, err := loadSpool(root, 0, server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	c := Client{ctx: t.Context(), spool: s, endpoint: server.URL, http: server.Client()}
	now := time.Now().UTC()
	c.storeFailure(pendingEvent{event: event{Time: now, Type: "streambridge.alert"}, NotBefore: now.Add(time.Second)})
	c.storeFailure(pendingEvent{event: event{Time: now, Type: "streambridge.alert", Alert: status.Alert{Source: "ready"}}})
	c.replayAt(now)
	server.Close()
	if len(s.items) != 1 || !bytes.Contains([]byte(received), []byte("ready")) || bytes.Contains([]byte(received), []byte("not_before")) {
		t.Fatal("eligible event blocked or journal metadata sent")
	}
	// A nonempty directory at the journal path forces deletion to fail,
	// even for privileged CI accounts.
	if err := root.Remove(s.name); err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(s.name, 0700); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(s.name+"/busy", nil, 0600); err != nil {
		t.Fatal(err)
	}
	c.replayAt(now.Add(replayTTL))
	if !s.dirty || c.Snapshot().Backlog != 0 || c.Snapshot().SpoolErrors != 1 {
		t.Fatal(c.Snapshot())
	}
	if err := root.Remove(s.name + "/busy"); err != nil {
		t.Fatal(err)
	}
	c.replayOne()
	if _, err := root.Stat(s.name); !os.IsNotExist(err) || s.dirty {
		t.Fatal("pending delete not retried")
	}
	c.replayOne()
	if c.Snapshot().SpoolErrors != 1 {
		t.Fatal("clean journal retried")
	}
}
