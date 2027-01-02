package webhook

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"streambridge/internal/config"
)

func noticeForTest() WorkflowNotice {
	return WorkflowNotice{Receiver: "operations", Level: "warning", Graph: "sensor", Revision: 1, Node: "notify", Origin: "http"}
}

func TestWorkflowWebhookQueueAndShutdown(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	defer close(release)
	client, err := New(t.Context(), config.WebhookConfig{Endpoint: server.URL, ID: "operations", WorkflowEvents: true, TimeoutSeconds: 2, QueueSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if receipt, err := client.NotifyWorkflow(noticeForTest()); err != nil || receipt == "" {
		t.Fatal("missing queue receipt", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("worker did not start")
	}
	if _, err := client.NotifyWorkflow(noticeForTest()); err != nil {
		t.Fatal(err)
	}
	if receipt, err := client.NotifyWorkflow(noticeForTest()); !errors.Is(err, ErrQueueFull) || receipt != "" {
		t.Fatal("queue full must reject without a receipt", err)
	}
	if snapshot := client.Snapshot(); snapshot.Dropped != 1 || snapshot.Pending != 1 || snapshot.Sent != 0 {
		t.Fatalf("unexpected view during blocked request: %+v", snapshot)
	}
	client.Close()
	if snapshot := client.Snapshot(); snapshot.Pending != 0 || snapshot.Dropped != 2 {
		t.Fatalf("shutdown retained pending notifications: %+v", snapshot)
	}
	if _, err := client.NotifyWorkflow(noticeForTest()); !errors.Is(err, ErrUnavailable) {
		t.Fatal("shut-down receiver accepted a notification", err)
	}
}

func BenchmarkWorkflowWebhookAdmission(b *testing.B) {
	client := &Client{ctx: b.Context(), queue: make(chan notification, 1), workflowReceiver: "operations"}
	notice := noticeForTest()
	b.ReportAllocs()
	for b.Loop() {
		if _, err := client.NotifyWorkflow(notice); err != nil {
			b.Fatal(err)
		}
		<-client.queue
	}
}

func TestWebhookCloseRetiresOnlyItsReceiverConnection(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	states := make(chan http.ConnState, 8)
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) { states <- state }
	server.Start()
	defer server.Close()
	client, err := New(t.Context(), config.WebhookConfig{Endpoint: server.URL, ID: "operations", WorkflowEvents: true, TimeoutSeconds: 2, QueueSize: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.NotifyWorkflow(noticeForTest()); err != nil {
		t.Fatal(err)
	}
	waitFor := func(want http.ConnState) {
		t.Helper()
		timeout := time.NewTimer(time.Second)
		defer timeout.Stop()
		for {
			select {
			case got := <-states:
				if got == want {
					return
				}
			case <-timeout.C:
				t.Fatal("webhook connection did not reach", want)
			}
		}
	}
	waitFor(http.StateIdle)
	client.Close()
	waitFor(http.StateClosed)
}

func TestWorkflowWebhookSpoolReceiptAndRevocation(t *testing.T) {
	for _, revoke := range []bool{false, true} {
		name := "retain"
		if revoke {
			name = "revoke"
		}
		t.Run(name, func(t *testing.T) {
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			requests := make(chan string, 3)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests <- r.Header.Get("X-StreamBridge-Event-ID")
				if len(requests) == 1 {
					w.Header().Set("Retry-After", "30")
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			defer server.Close()
			cfg := config.WebhookConfig{Endpoint: server.URL, Secret: "loopback-test-only", ID: "operations", WorkflowEvents: true, TimeoutSeconds: 2, QueueSize: 1}
			client, err := NewWithSpool(t.Context(), cfg, root, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			notice := noticeForTest()
			notice.Origin = "calendar_interval"
			receipt, err := client.NotifyWorkflow(notice)
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(2 * time.Second)
			for client.Snapshot().Backlog != 1 && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			client.Close()
			initial := client.Snapshot()
			if initial.Backlog != 1 || len(initial.Recent) != 1 || initial.Recent[0].Receipt != receipt || initial.Recent[0].Outcome != "http_status" {
				t.Fatalf("missing linked deferred attempt: %+v", initial)
			}
			if revoke {
				cfg.WorkflowEvents = false
				second, err := NewWithSpool(t.Context(), cfg, root, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer second.Close()
				deadline = time.Now().Add(2 * time.Second)
				for second.Snapshot().Backlog != 0 && time.Now().Before(deadline) {
					time.Sleep(5 * time.Millisecond)
				}
				if s := second.Snapshot(); s.Backlog != 0 || s.Dropped != 1 || len(requests) != 1 {
					t.Fatalf("revoked notification replayed or retained: %+v", s)
				}
				return
			}
			journal, err := loadSpool(root, 0, cfg.Endpoint, cfg.Secret)
			if err != nil || len(journal.items) != 1 || journal.items[0].Workflow == nil ||
				journal.items[0].Workflow.Origin != notice.Origin {
				t.Fatal("workflow journal did not round-trip", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			replay := &Client{ctx: ctx, endpoint: cfg.Endpoint, secret: cfg.Secret, workflowReceiver: cfg.ID, http: server.Client(), spool: journal}
			next := journal.items[0].NotBefore
			replay.replayAt(next.Add(-time.Second))
			if len(requests) != 1 {
				t.Fatal("workflow bypassed Retry-After")
			}
			replay.replayAt(next)
			result := replay.Snapshot()
			if len(requests) != 2 || result.Replayed != 1 || len(result.Recent) != 1 || result.Recent[0].Receipt != receipt || result.Recent[0].Outcome != "sent" {
				t.Fatalf("missing linked replay success: %+v", result)
			}
			if <-requests != receipt || <-requests != receipt {
				t.Fatal("replay changed the dedup key")
			}
		})
	}
}
