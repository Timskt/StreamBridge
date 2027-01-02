package editor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/automation"
	"streambridge/internal/config"
)

const workflowAuditLimit = 128
const workflowAuditTTL = 24 * time.Hour

// Keep the authorization decision separate from the eventual execution. A
// client retry receives a distinct sequence even when its event ID is reused.
type workflowAuditRequest struct {
	Sequence  uint64    `json:"sequence,string"`
	At        time.Time `json:"at"`
	Role      string    `json:"role"`
	Account   string    `json:"account,omitempty"`
	Origin    string    `json:"origin"`
	Operation string    `json:"operation"`
	Decision  string    `json:"decision"`
	Status    int       `json:"http_status,omitempty"`
}

type workflowAuditRecord struct {
	workflowAuditRequest
	Action    string `json:"action,omitempty"`
	GraphSlot int    `json:"graph_slot,omitempty"`
	automation.WorkflowAuditOutcome
}

type workflowAuditView struct {
	Limit       int                   `json:"limit"`
	TTLSeconds  int                   `json:"ttl_seconds"`
	Overwritten uint64                `json:"overwritten"`
	Expired     uint64                `json:"expired"`
	Records     []workflowAuditRecord `json:"records"`
}

type workflowAuditLog struct {
	sequence    atomic.Uint64
	mu          sync.Mutex
	entries     []workflowAuditRequest
	first       int
	count       int
	overwritten uint64
	expired     uint64
	closed      bool
}

// All timestamps are local completion times. Keep the monotonic component
// until projection and release references on the next read or append.
func (log *workflowAuditLog) expire(now time.Time) {
	for log.count > 0 && now.Sub(log.entries[log.first].At) >= workflowAuditTTL {
		log.entries[log.first] = workflowAuditRequest{}
		log.first = (log.first + 1) % workflowAuditLimit
		log.count--
		log.expired++
	}
	if log.count == 0 {
		log.entries = nil
		log.first = 0
	}
}

func (log *workflowAuditLog) add(entry workflowAuditRequest) {
	log.mu.Lock()
	defer log.mu.Unlock()
	if log.closed {
		return
	}
	entry.At = time.Now()
	log.expire(entry.At)
	if log.entries == nil {
		log.entries = make([]workflowAuditRequest, workflowAuditLimit)
	}
	index := (log.first + log.count) % workflowAuditLimit
	log.entries[index] = entry
	if log.count == workflowAuditLimit {
		log.first = (log.first + 1) % workflowAuditLimit
		log.overwritten++
	} else {
		log.count++
	}
}

func (log *workflowAuditLog) snapshot(now time.Time) workflowAuditView {
	log.mu.Lock()
	defer log.mu.Unlock()
	log.expire(now)
	view := workflowAuditView{Limit: workflowAuditLimit, TTLSeconds: int(workflowAuditTTL / time.Second), Overwritten: log.overwritten,
		Expired: log.expired, Records: make([]workflowAuditRecord, log.count)}
	for i := range view.Records {
		entry := log.entries[(log.first+log.count-1-i)%workflowAuditLimit]
		entry.At = entry.At.UTC()
		view.Records[i].workflowAuditRequest = entry
	}
	return view
}

func (log *workflowAuditLog) close() {
	log.mu.Lock()
	defer log.mu.Unlock()
	log.closed = true
	log.entries = nil
	log.first, log.count = 0, 0
}

// Only an integration account resolved from the private configuration can
// identify a caller. Suppress even that ID if it doubles as a login code.
func (s *Server) newAuditRequest(origin, operation, role string, account *monitorAccount) workflowAuditRequest {
	switch role {
	case "editor", "read_only", "integration", "observer", "viewer", "unbound":
	default:
		role = "unknown"
	}
	entry := workflowAuditRequest{Sequence: s.workflowAudit.sequence.Add(1), Origin: origin, Operation: operation, Role: role}
	if account == nil || account.Role != "integration" || !config.ValidAccountID(account.ID) {
		return entry
	}
	contains := func(secret string) bool { return secret != "" && strings.Contains(account.ID, secret) }
	if contains(s.code) || contains(s.readOnlyCode) {
		return entry
	}
	for i := range s.accounts {
		if contains(s.accounts[i].Code) {
			return entry
		}
	}
	entry.Account = account.ID
	return entry
}

// Only bounded command handlers use this writer. In particular,
// previews, history readers, long polling and login attempts never pass here.
type workflowAuditWriter struct {
	http.ResponseWriter
	entry workflowAuditRequest
}

func (s *Server) auditWriter(w http.ResponseWriter, r *http.Request, role string, account *monitorAccount) *workflowAuditWriter {
	if app.Lite || r.Method != http.MethodPost {
		return nil
	}
	origin := "manual"
	var operation string
	switch r.URL.Path {
	case "/api/workflow/input":
		origin, operation = "http", "trigger"
	case "/api/workflow":
		if r.URL.RawQuery != "" && r.URL.Query().Has("view") {
			return nil // Read-only views never accept commands.
		}
		operation = "action"
	case "/api/workflow/graphs":
		operation = "graph"
	case "/api/variables":
		operation = "variable_write"
	case "/api/recording/trigger":
		operation = "recording_trigger"
	default:
		return nil
	}
	if account != nil && account.Role == "integration" {
		origin = "http"
	}
	return &workflowAuditWriter{ResponseWriter: w, entry: s.newAuditRequest(origin, operation, role, account)}
}

func (w *workflowAuditWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// MaxBytesReader signals the HTTP server to close oversized requests using a
// private interface on the original writer. It does not follow Unwrap.
func commandBody(w http.ResponseWriter, r *http.Request, limit int64) io.ReadCloser {
	if audit, ok := w.(*workflowAuditWriter); ok {
		w = audit.Unwrap()
	}
	return http.MaxBytesReader(w, r.Body, limit)
}

func (w *workflowAuditWriter) WriteHeader(status int) {
	if w.entry.Status == 0 && status >= 200 {
		w.entry.Status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *workflowAuditWriter) Write(data []byte) (int, error) {
	if w.entry.Status == 0 {
		w.entry.Status = http.StatusOK
	}
	return w.ResponseWriter.Write(data)
}

func (w *workflowAuditWriter) finish(log *workflowAuditLog) {
	if w.entry.Decision == "" {
		w.entry.Decision = w.decision()
	}
	log.add(w.entry)
}

func (w *workflowAuditWriter) decision() string {
	switch reason := w.Header().Get("X-Workflow-Reason"); reason {
	case "duplicate", "cooldown", "paused", "revision", "receipt_unavailable":
		return reason
	}
	switch w.entry.Status {
	case http.StatusOK:
		return "ok"
	case http.StatusAccepted:
		return "accepted"
	case http.StatusForbidden, http.StatusUnauthorized:
		return "denied"
	case http.StatusTooManyRequests:
		return "busy"
	case http.StatusConflict:
		return "conflict"
	case 0:
		return "interrupted"
	}
	if w.entry.Status >= 500 {
		return "unavailable"
	}
	return "rejected"
}

func workflowAuditID(w http.ResponseWriter) uint64 {
	if writer, ok := w.(*workflowAuditWriter); ok {
		return writer.entry.Sequence
	}
	return 0
}

func auditWorkflowOperation(w http.ResponseWriter, operation string) {
	writer, ok := w.(*workflowAuditWriter)
	if !ok {
		return
	}
	switch operation {
	case "trigger", "debug", "simulate", "replay", "schedule_preview", "save", "delete", "restore", "pause", "resume",
		"restore_preview", "import_yaml", "export_yaml", "set_preview", "set_apply":
		writer.entry.Operation = operation
	}
}

// A completed isolated check can return HTTP 200 with valid=false.
func auditWorkflowCheck(w http.ResponseWriter, err error) {
	if writer, ok := w.(*workflowAuditWriter); ok {
		writer.entry.Decision = "valid"
		if err != nil {
			writer.entry.Decision = "invalid"
		}
	}
}

func mqttAuditDecision(err error, pending bool) string {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "interrupted"
	case errors.Is(err, automation.ErrWorkflowNode), errors.Is(err, automation.ErrVariablePermission):
		return "denied"
	case errors.Is(err, automation.ErrWorkflowDuplicate):
		return "duplicate"
	case errors.Is(err, automation.ErrWorkflowCooldown):
		return "cooldown"
	case errors.Is(err, automation.ErrWorkflowEventLimit), errors.Is(err, automation.ErrWorkflowConcurrency):
		return "busy"
	case errors.Is(err, automation.ErrWorkflowReceipt):
		return "receipt_unavailable"
	case errors.Is(err, errWorkflowGraphPaused):
		return "paused"
	case errors.Is(err, errWorkflowRevision):
		return "revision"
	case err != nil:
		return "rejected"
	case pending:
		return "accepted"
	default:
		return "ok"
	}
}

func (s *Server) serveWorkflowAudit(w http.ResponseWriter, r *http.Request, query url.Values) {
	if app.Lite {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		fail(w, http.StatusMethodNotAllowed, "操作审计只接受 GET 请求")
		return
	}
	if !workflowReadOriginAllowed(r) {
		fail(w, http.StatusForbidden, "仅允许工作台同源访问")
		return
	}
	graph := query.Get("graph")
	if !validVariableQuery(query, "graph") || query.Has("graph") && !config.ValidWorkflowID(graph) ||
		r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		fail(w, http.StatusBadRequest, "操作审计仅接受 view=audit 与可选的 graph 参数")
		return
	}
	respond(w, http.StatusOK, s.workflowAuditView(graph))
}

func (s *Server) workflowAuditView(graph string) workflowAuditView {
	view := s.workflowAudit.snapshot(time.Now())
	if len(view.Records) == 0 {
		return view
	}
	s.workflowMu.Lock()
	workflow, definitions := s.workflow, s.workflowGraphs
	s.workflowMu.Unlock()
	outcomes := workflow.AuditOutcomes()
	selected := view.Records[:0]
	for _, record := range view.Records {
		outcome, found := outcomes[record.Sequence]
		if graph != "" && outcome.NodeID != "graph."+graph {
			continue
		}
		if found {
			record.attach(outcome, definitions)
		}
		selected = append(selected, record)
	}
	view.Records = selected
	return view
}

func (record *workflowAuditRecord) attach(outcome automation.WorkflowAuditOutcome, definitions *workflowGraphState) {
	if id, graph := strings.CutPrefix(outcome.NodeID, "graph."); graph {
		if definitions != nil {
			for index, def := range definitions.graphsAt(outcome.Revision) {
				if def.ID == id {
					record.GraphSlot = index + 1
					break
				}
			}
		}
		if knownWorkflowAction(outcome.LastStep) || outcome.LastStep == "hysteresis" {
			record.Action = outcome.LastStep
		}
	} else if knownWorkflowAction(outcome.NodeID) {
		record.Action = outcome.NodeID
	}
	outcome.NodeID, outcome.LastStep = "", ""
	record.WorkflowAuditOutcome = outcome
}
