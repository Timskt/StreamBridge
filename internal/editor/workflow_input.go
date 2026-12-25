package editor

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"sync/atomic"

	"streambridge/internal/automation"
)

const workflowInputLimit = 16 << 10

type workflowInputStats struct {
	accepted  atomic.Uint64
	rejected  atomic.Uint64
	duplicate atomic.Uint64
}

type workflowInputSnapshot struct {
	Accepted  uint64
	Rejected  uint64
	Duplicate uint64
}

func (s *workflowInputStats) snapshot() workflowInputSnapshot {
	if s == nil {
		return workflowInputSnapshot{}
	}
	return workflowInputSnapshot{Accepted: s.accepted.Load(), Rejected: s.rejected.Load(), Duplicate: s.duplicate.Load()}
}

func (s workflowInputSnapshot) json() map[string]uint64 {
	return map[string]uint64{"accepted": s.Accepted, "rejected": s.Rejected, "duplicate": s.Duplicate}
}

// workflowInputAPI accepts a bounded JSON event from a local automation caller
// or a trusted webhook relay. Authentication is inherited from the editor
// bearer code in ServeHTTP. It intentionally does not require Origin, while
// Host and cross-site fetch checks remain enforced by the outer handler.
// Event IDs are passed to Workflow for deduplication, cooldown, retry and
// bounded execution history. No goroutine or unbounded queue is created here.
func (s *Server) workflowInputAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.workflowInput.rejected.Add(1)
		fail(w, http.StatusMethodNotAllowed, "请使用 POST")
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || kind != "application/json" {
		s.workflowInput.rejected.Add(1)
		fail(w, http.StatusUnsupportedMediaType, "仅允许 application/json")
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, workflowInputLimit))
	decoder.DisallowUnknownFields()
	var fields map[string]json.RawMessage
	if err := decoder.Decode(&fields); err != nil || decoder.Decode(new(any)) != io.EOF {
		s.workflowInput.rejected.Add(1)
		fail(w, http.StatusBadRequest, "请检查自动化事件 JSON 和请求大小")
		return
	}
	for key := range fields {
		if key != "event_id" && key != "node_id" && key != "payload" {
			s.workflowInput.rejected.Add(1)
			fail(w, http.StatusBadRequest, "自动化事件包含未知字段")
			return
		}
	}
	var eventID, nodeID string
	if err := json.Unmarshal(fields["event_id"], &eventID); err != nil {
		eventID = ""
	}
	if err := json.Unmarshal(fields["node_id"], &nodeID); err != nil {
		nodeID = ""
	}
	idempotency := r.Header.Get("X-Idempotency-Key")
	if eventID == "" {
		eventID = idempotency
	} else if idempotency != "" && idempotency != eventID {
		s.workflowInput.rejected.Add(1)
		fail(w, http.StatusBadRequest, "event_id 与 X-Idempotency-Key 不一致")
		return
	}
	if eventID == "" || nodeID == "" {
		s.workflowInput.rejected.Add(1)
		fail(w, http.StatusBadRequest, "自动化事件需要 event_id 或 X-Idempotency-Key，以及 node_id")
		return
	}
	payload := fields["payload"]
	if len(payload) == 0 {
		payload = json.RawMessage("{}")
	}
	workflow, err := s.workflowForEditor()
	if err != nil {
		s.workflowInput.rejected.Add(1)
		fail(w, http.StatusServiceUnavailable, "工作流服务暂不可用")
		return
	}
	result, err := workflow.Trigger(r.Context(), automation.WorkflowEvent{ID: eventID, NodeID: nodeID, Payload: payload}, s.executeWorkflow)
	if err != nil {
		if errors.Is(err, automation.ErrWorkflowDuplicate) {
			s.workflowInput.duplicate.Add(1)
		} else {
			s.workflowInput.rejected.Add(1)
		}
		s.workflowError(w, err)
		return
	}
	if !result.Pending && !result.Success {
		s.workflowInput.rejected.Add(1)
		fail(w, http.StatusUnprocessableEntity, "自动化动作未能应用")
		return
	}
	s.workflowInput.accepted.Add(1)
	statusCode := http.StatusOK
	if result.Pending {
		statusCode = http.StatusAccepted
	}
	respond(w, statusCode, map[string]any{"execution": result, "input": s.workflowInput.snapshot().json()})
}
