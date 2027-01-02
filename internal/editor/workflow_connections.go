//go:build !lite && !liteweb

package editor

import (
	"net/http"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/webhook"
)

// Position, not a configured client ID, endpoint, receipt or file name, is
// the join key. MQTT and Webhook use 0 for the primary connection. Adapter
// slots follow the private deployment allowlist starting at 1.
type workflowConnections struct {
	SampledAtMS   int64                    `json:"sampled_at_ms"`
	MQTT          []app.MQTTConnection     `json:"mqtt,omitempty"`
	Webhooks      []workflowHookConnection `json:"webhooks,omitempty"`
	AdapterStatus string                   `json:"adapter_status"`
	AdapterCount  int                      `json:"adapter_count"`
	Adapters      []map[string]any         `json:"adapters,omitempty"`
}

type workflowHookConnection struct {
	Slot           int                 `json:"slot"`
	State          string              `json:"state"`
	WorkflowEvents bool                `json:"workflow_events,omitempty"`
	Sent           uint64              `json:"sent,string"`
	Failed         uint64              `json:"failed,string"`
	Retried        uint64              `json:"retried,string"`
	Dropped        uint64              `json:"dropped,string"`
	Capacity       int                 `json:"capacity"`
	Pending        int                 `json:"pending"`
	Spooling       bool                `json:"spooling,omitempty"`
	Backlog        int32               `json:"backlog,omitempty"`
	Replayed       uint64              `json:"replayed,string,omitempty"`
	Expired        uint64              `json:"expired,string,omitempty"`
	SpoolErrors    uint64              `json:"spool_errors,string,omitempty"`
	Latest         *workflowHookResult `json:"latest,omitempty"`
	LastFailure    *workflowHookResult `json:"last_failure,omitempty"`
}

type workflowHookResult struct {
	Outcome    string `json:"outcome"`
	FinishedMS int64  `json:"finished_ms"`
	Attempts   int    `json:"attempts"`
	HTTPStatus int    `json:"http_status,omitempty"`
	ElapsedMS  int64  `json:"elapsed_ms"`
}

// Webhooks have no persistent link to test. Report the last actual delivery
// and recent failure, keeping cumulative and current queue pressure separate.
func hookConnection(slot int, h webhook.Snapshot) workflowHookConnection {
	item := workflowHookConnection{Slot: slot, WorkflowEvents: h.WorkflowEvents, Sent: h.Sent, Failed: h.Failed,
		Retried: h.Retried, Dropped: h.Dropped, Capacity: h.Capacity, Pending: h.Pending, Spooling: h.Spooling,
		Backlog: h.Backlog, Replayed: h.Replayed, Expired: h.Expired, SpoolErrors: h.SpoolErrors}
	for i, delivery := range h.Recent {
		if i > 0 && delivery.Outcome == "sent" {
			continue
		}
		event := &workflowHookResult{FinishedMS: delivery.FinishedMS, Attempts: delivery.Attempts, HTTPStatus: delivery.HTTPStatus, ElapsedMS: delivery.ElapsedMS}
		switch delivery.Outcome {
		case "sent", "transport", "request", "encode", "http_status":
			event.Outcome = delivery.Outcome
		default:
			event.Outcome = "unknown"
		}
		if i == 0 {
			item.Latest = event
		}
		if delivery.Outcome != "sent" {
			item.LastFailure = event
			break
		}
	}
	switch {
	case h.Disabled:
		item.State = "paused"
	case h.Capacity == 0:
		item.State = "unavailable"
	case h.Pending >= h.Capacity:
		item.State = "full"
	case h.Backlog > 0:
		item.State = "backlog"
	case item.Latest == nil:
		item.State = "idle"
	case item.Latest.Outcome == "sent":
		item.State = "sent"
	default:
		item.State = "failed"
	}
	return item
}

func (s *Server) serveWorkflowConnections(w http.ResponseWriter, r *http.Request) {
	if s.gateway == nil {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(w, http.StatusMethodNotAllowed, "仅支持读取外部连接快照")
		return
	}
	if !workflowReadOriginAllowed(r) || len(r.Header.Values("Authorization")) != 1 || len(r.Header.Values("Origin")) > 1 || len(r.Header.Values("Sec-Fetch-Site")) > 1 {
		fail(w, http.StatusForbidden, "仅允许工作台同源访问")
		return
	}
	if r.URL.RawQuery != "view=connections" || r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		fail(w, http.StatusBadRequest, "外部连接只接受无请求体的 view=connections 查询")
		return
	}
	if r.Context().Err() != nil {
		return
	}
	view := s.connectionSnapshot(r)
	if r.Context().Err() == nil {
		respond(w, http.StatusOK, view)
	}
}

func (s *Server) connectionSnapshot(r *http.Request) workflowConnections {
	// Integration definitions are immutable for the lifetime of this gateway.
	// Never mix draft or saved-but-not-restarted settings with live counters.
	view := workflowConnections{MQTT: s.gateway.MQTTConnections()}
	if cfg, ok := s.gateway.ConfigSnapshot(); ok && cfg.Webhook.Endpoint != "" {
		view.Webhooks = append(view.Webhooks, hookConnection(0, s.gateway.WebhookStatus()))
	}
	for i, receiver := range s.gateway.WebhookStatuses() {
		view.Webhooks = append(view.Webhooks, hookConnection(i+1, receiver))
	}
	now := time.Now()
	view.SampledAtMS = now.UnixMilli()
	if s.adapterMonitor != nil {
		view.AdapterCount = len(s.adapterMonitor.aliases)
	}
	view.Adapters, view.AdapterStatus = s.adapterMonitor.sample(r, now)
	for i, row := range view.Adapters {
		delete(row, "alias")
		row["slot"] = i + 1
	}
	return view
}
