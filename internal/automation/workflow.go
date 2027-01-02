package automation

import (
	"container/heap"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

var (
	ErrWorkflowLimits      = errors.New("workflow limits are invalid")
	ErrWorkflowNode        = errors.New("workflow node is invalid or unavailable")
	ErrWorkflowDuplicate   = errors.New("workflow event was already accepted")
	ErrWorkflowCooldown    = errors.New("workflow node is cooling down")
	ErrWorkflowConcurrency = errors.New("workflow concurrency limit reached")
	ErrWorkflowEventLimit  = errors.New("workflow deduplication capacity reached")
	ErrWorkflowAttempts    = errors.New("workflow action failed after retry limit")
	ErrWorkflowPayload     = errors.New("workflow event payload exceeds its limit")
)

// WorkflowLimits bound every retained workflow structure. Workflow never
// starts a goroutine or timer. Call Advance with the current time to release
// debounced events. A nil clock uses time.Now.
type WorkflowLimits struct {
	MaxNodes        int
	MaxHistory      int
	MaxConcurrency  int
	MaxAttempts     int
	MaxPayloadBytes int
	MaxSeenEvents   int
	DedupWindow     time.Duration
}

// WorkflowNode is a bounded action declaration. Action is an opaque stable
// identifier resolved by the caller's executor. Cooldown starts when execution
// is accepted, including a failed execution, to prevent retry storms.
type WorkflowNode struct {
	ID       string
	Action   string
	Timeout  time.Duration
	Cooldown time.Duration
	Debounce time.Duration
	Attempts int
}

// WorkflowEvent is copied before it is retained. Event IDs are the deduplication
// key and must remain stable across retries from an upstream system.
type WorkflowEvent struct {
	ID      string
	NodeID  string
	Payload []byte
	At      time.Time
	Origin  string
	// An optional process-local request sequence, independent of the producer's
	// event ID, the deduplication key and durable delivery receipts.
	AuditID uint64 `json:"-"`

	// A trusted caller may request delivery status for retries from this
	// principal. Graph inputs share the global event ID across transports.
	ReceiptScope   string `json:"-"`
	PersistReceipt bool   `json:"-"`
	receipt        *workflowReceipt
}

// WorkflowExecutor performs one bounded action. It must respect ctx and should
// return a stable error for retryable failures. It must not call back into the
// same Workflow while holding an external lock.
type WorkflowExecutor func(context.Context, WorkflowNode, WorkflowEvent) error

type WorkflowExecution struct {
	EventID   string               `json:"event_id"`
	NodeID    string               `json:"node_id"`
	Action    string               `json:"action"`
	Origin    string               `json:"origin,omitempty"`
	Received  time.Time            `json:"received,omitzero"`
	Pending   bool                 `json:"pending"`
	Success   bool                 `json:"success"`
	Attempts  int                  `json:"attempts"`
	Started   time.Time            `json:"started"`
	Finished  time.Time            `json:"finished"`
	ElapsedUS int64                `json:"elapsed_us"`
	Error     string               `json:"error,omitempty"`
	Trace     []WorkflowGraphTrace `json:"trace,omitempty"`
	Revision  uint64               `json:"revision,omitempty"`

	// Only returned with ErrWorkflowDuplicate to a caller requesting receipts.
	DuplicateStatus string `json:"-"`
	interruption    string
	auditID         uint64
}

type workflowPending struct {
	event    WorkflowEvent
	due      time.Time
	node     WorkflowNode
	revision uint64
	trace    *[]WorkflowGraphTrace
	graph    WorkflowExecutor
}

type workflowSeen struct {
	key     string
	expires time.Time
	receipt *workflowReceipt
}

const scopedEventPrefix = "\x01"

// One shared entry per accepted ID. Restored delivery deadlines and explicit
// event times may arrive out of order, so FIFO expiry is insufficient.
type workflowExpirations []*workflowSeen

func (q workflowExpirations) Len() int           { return len(q) }
func (q workflowExpirations) Less(i, j int) bool { return q[i].expires.Before(q[j].expires) }
func (q workflowExpirations) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *workflowExpirations) Push(value any)    { *q = append(*q, value.(*workflowSeen)) }
func (q *workflowExpirations) Pop() any {
	last := len(*q) - 1
	item := (*q)[last]
	(*q)[last] = nil
	*q = (*q)[:last]
	return item
}

// One receipt per admitted, tracked event. A late completion updates only its
// own receipt, even after this ID has expired and been used again. The workflow
// lock guards status. No caller identity, payload or action result is retained.
type workflowReceipt struct {
	identity [sha256.Size]byte
	status   string
}

func (event WorkflowEvent) receiptIdentity() [sha256.Size]byte {
	h := sha256.New()
	// Scope comes from the authenticated caller. Origin and node are tokens.
	h.Write([]byte(event.ReceiptScope))
	h.Write([]byte{0})
	h.Write([]byte(event.Origin))
	h.Write([]byte{0})
	h.Write([]byte(event.NodeID))
	h.Write([]byte{0})
	h.Write(event.Payload)
	var digest [sha256.Size]byte
	h.Sum(digest[:0])
	return digest
}

func (event WorkflowEvent) markReceipt(status string) {
	if event.receipt != nil {
		event.receipt.status = status
	}
}

// Workflow is a concurrency-safe, synchronous workflow arbiter. Immediate
// actions run in Trigger. Debounced actions are stored once per node and run
// from Advance. All maps and histories are bounded by WorkflowLimits.
type Workflow struct {
	mu         sync.Mutex
	limits     WorkflowLimits
	now        func() time.Time
	nodes      map[string]WorkflowNode
	pending    map[string]workflowPending
	seen       map[string]*workflowSeen
	expiring   workflowExpirations
	scoped     int
	deliveries *workflowDeliveryStore
	cooldown   map[string]time.Time
	history    []WorkflowExecution
	notRun     []workflowNotRun
	notRunNext int
	active     int
}

func NewWorkflow(limits WorkflowLimits, now func() time.Time) (*Workflow, error) {
	if limits.MaxNodes <= 0 || limits.MaxHistory <= 0 || limits.MaxConcurrency <= 0 || limits.MaxAttempts <= 0 || limits.MaxPayloadBytes < 0 || limits.MaxSeenEvents < 0 || limits.DedupWindow <= 0 {
		return nil, ErrWorkflowLimits
	}
	if limits.MaxSeenEvents == 0 {
		limits.MaxSeenEvents = 4096
	}
	if now == nil {
		now = time.Now
	}
	return &Workflow{limits: limits, now: now, nodes: make(map[string]WorkflowNode), pending: make(map[string]workflowPending), seen: make(map[string]*workflowSeen), cooldown: make(map[string]time.Time)}, nil
}

// Reserve the last quarter of the shared deduplication budget for ordinary
// workflows. With direct inputs idle, all slots are available to them.
func (w *Workflow) scopedLimit() int {
	return w.limits.MaxSeenEvents - w.limits.MaxSeenEvents/4
}

func (w *Workflow) AddNode(node WorkflowNode) error {
	if !workflowToken(node.ID) || !workflowToken(node.Action) || node.Timeout <= 0 || node.Timeout > time.Hour || node.Cooldown < 0 || node.Cooldown > 24*time.Hour || node.Debounce < 0 || node.Debounce > time.Hour || node.Attempts < 0 {
		return ErrWorkflowNode
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, exists := w.nodes[node.ID]; !exists && len(w.nodes) >= w.limits.MaxNodes {
		return ErrWorkflowNode
	}
	if node.Attempts == 0 {
		node.Attempts = w.limits.MaxAttempts
	}
	if node.Attempts > w.limits.MaxAttempts {
		return ErrWorkflowNode
	}
	node.ID, node.Action = strings.Clone(node.ID), strings.Clone(node.Action)
	w.nodes[node.ID] = node
	return nil
}

func (w *Workflow) RemoveNode(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.nodes, id)
	if w.discardPending(id, "canceled") {
		_ = w.commitDeliveries()
	}
	delete(w.cooldown, id)
}

func (w *Workflow) discardPending(id, status string) bool {
	pending, ok := w.pending[id]
	if !ok {
		return false
	}
	w.noteNotRun(pending.event, pending.revision, status)
	pending.event.markReceipt(status)
	clear(pending.event.Payload)
	delete(w.pending, id)
	return pending.event.PersistReceipt
}

// Nodes returns a stable, bounded copy of the registered action declarations.
// Callers use this for diagnostics and configuration UIs. It never exposes
// pending payloads or internal deduplication state.
func (w *Workflow) Nodes() []WorkflowNode {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	result := make([]WorkflowNode, 0, len(w.nodes))
	for _, node := range w.nodes {
		result = append(result, node)
	}
	slices.SortFunc(result, func(a, b WorkflowNode) int { return strings.Compare(a.ID, b.ID) })
	return result
}

// PendingCount reports the number of debounced events waiting for Advance.
// The caller's scheduler controls when pending work is released.
func (w *Workflow) PendingCount() int {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.pending)
}

// CancelPending drops a delayed action without allowing its ID to be replayed.
// An empty node ID releases all pending payloads on shutdown.
func (w *Workflow) CancelPending(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	changed := false
	for key := range w.pending {
		if id == "" || id == key {
			if w.discardPending(key, "canceled") {
				changed = true
			}
		}
	}
	if changed {
		// Batch shutdown in one write. A failure leaves the original
		// uncertainty markers in place for the next process.
		_ = w.commitDeliveries()
	}
}

// NextPending returns the earliest deadline for a shared scheduler timer.
func (w *Workflow) NextPending() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	var earliest time.Time
	for id, pending := range w.pending {
		due := pending.due
		if until := w.cooldown[id]; until.After(due) {
			due = until
		}
		if earliest.IsZero() || due.Before(earliest) {
			earliest = due
		}
	}
	return earliest
}

// Trigger accepts an event and either executes it synchronously or stores the
// trailing edge of a debounce window. Duplicate IDs within DedupWindow are
// rejected before an action can run twice.
func (w *Workflow) Trigger(ctx context.Context, event WorkflowEvent, execute WorkflowExecutor) (WorkflowExecution, error) {
	return w.trigger(ctx, event, "", nil, 0, nil, execute)
}

// TriggerScoped isolates an independently numbered, locally configured input.
// It shares admission limits and history but never creates delivery receipts.
func (w *Workflow) TriggerScoped(ctx context.Context, scope string, event WorkflowEvent, execute WorkflowExecutor) (WorkflowExecution, error) {
	if scope == "" || len(scope) > 128 || event.ReceiptScope != "" || event.PersistReceipt {
		return WorkflowExecution{}, ErrWorkflowNode
	}
	return w.trigger(ctx, event, scope, nil, 0, nil, execute)
}

// TriggerGraph uses the same admission and history limits as registered actions.
func (w *Workflow) TriggerGraph(ctx context.Context, event WorkflowEvent, node WorkflowNode, revision uint64, execute func(context.Context, WorkflowEvent) ([]WorkflowGraphTrace, error)) (WorkflowExecution, error) {
	if execute == nil {
		return WorkflowExecution{}, ErrWorkflowNode
	}
	var trace []WorkflowGraphTrace
	return w.trigger(ctx, event, "", &node, revision, &trace, func(ctx context.Context, _ WorkflowNode, event WorkflowEvent) error {
		steps, err := execute(ctx, event)
		trace = steps
		return err
	})
}

func (w *Workflow) trigger(ctx context.Context, event WorkflowEvent, scope string, declaration *WorkflowNode, revision uint64, trace *[]WorkflowGraphTrace, execute WorkflowExecutor) (WorkflowExecution, error) {
	if execute == nil || ctx == nil || !workflowToken(event.ID) || len(event.Payload) > w.limits.MaxPayloadBytes {
		if len(event.Payload) > w.limits.MaxPayloadBytes {
			return WorkflowExecution{}, ErrWorkflowPayload
		}
		return WorkflowExecution{}, ErrWorkflowNode
	}
	var identity [sha256.Size]byte
	if event.ReceiptScope != "" {
		identity = event.receiptIdentity()
	}
	w.mu.Lock()
	now := w.observe(event.At)
	w.prune(now)
	node, ok := w.nodes[event.NodeID]
	if declaration != nil {
		node = *declaration
		ok = node.ID == event.NodeID && node.Action == "graph" && node.Timeout > 0 && node.Timeout <= time.Hour &&
			node.Debounce >= 0 && node.Debounce <= time.Minute && node.Attempts == 1 && node.Cooldown >= 0 && node.Cooldown <= time.Hour
	}
	// The delayed queue uses the default executor. A scoped action requires
	// its own destination-bound executor for the entire call.
	if !ok || scope != "" && node.Debounce > 0 || !workflowToken(event.NodeID) || event.Origin != "" && !workflowToken(event.Origin) {
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowNode
	}
	if event.PersistReceipt && (event.ReceiptScope == "" || w.deliveries == nil || w.deliveries.commit == nil || w.deliveries.draining) {
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowReceipt
	}
	key := event.ID
	if scope != "" {
		// Global IDs are ASCII tokens and persisted receipt keys start with
		// NUL. This prefix belongs only to scoped, in-memory action IDs.
		key = scopedEventPrefix + scope + "\x00" + event.ID
	}
	prior, exists := w.seen[key]
	if !exists && scope == "" && (event.PersistReceipt || w.deliveries != nil && len(w.deliveries.entries) > 0) {
		digest := deliveryKey(sha256.Sum256([]byte(event.ID)))
		prior, exists = w.seen[digest]
		if event.PersistReceipt {
			key = digest
		}
	}
	if exists && now.Before(prior.expires) {
		w.noteNotRun(event, revision, "duplicate")
		var result WorkflowExecution
		if event.ReceiptScope != "" {
			result.DuplicateStatus = "conflict"
			if prior.receipt != nil && prior.receipt.identity == identity {
				result.DuplicateStatus = prior.receipt.status
			}
		}
		w.mu.Unlock()
		return result, ErrWorkflowDuplicate
	}
	if node.Debounce == 0 && w.active >= w.limits.MaxConcurrency {
		w.noteNotRun(event, revision, "concurrency")
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowConcurrency
	}
	if until := w.cooldown[node.ID]; !until.IsZero() && now.Before(until) {
		w.noteNotRun(event, revision, "cooldown")
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowCooldown
	}
	_, replacing := w.pending[node.ID]
	scopedFull := scope != "" && w.scoped >= w.scopedLimit()
	if scopedFull || len(w.seen) >= w.limits.MaxSeenEvents || event.PersistReceipt && len(w.deliveries.entries) >= WorkflowDeliveryLimit ||
		node.Cooldown > 0 && len(w.cooldown) >= w.limits.MaxSeenEvents ||
		node.Debounce > 0 && !replacing && len(w.pending) >= w.limits.MaxNodes {
		w.noteNotRun(event, revision, "capacity")
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowEventLimit
	}
	event = cloneWorkflowEvent(event, now)
	if scope == "" && !event.PersistReceipt {
		key = event.ID // retain the bounded copy rather than the caller's string
	}
	event.receipt = nil
	if event.ReceiptScope != "" {
		event.receipt = &workflowReceipt{identity: identity, status: "processing"}
		event.ReceiptScope = ""
	}
	entry := &workflowSeen{key: key, expires: now.Add(w.limits.DedupWindow), receipt: event.receipt}
	if event.PersistReceipt {
		w.deliveries.entries[key] = entry
		if err := w.commitDeliveries(); err != nil {
			delete(w.deliveries.entries, key)
			w.mu.Unlock()
			return WorkflowExecution{}, err
		}
	}
	w.rememberEvent(entry)
	// A slow disk must not turn a canceled request into a delayed action.
	if event.PersistReceipt && (ctx.Err() != nil || !w.now().Before(entry.expires)) {
		event.markReceipt("canceled")
		_ = w.commitDeliveries()
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowReceipt
	}
	if node.Debounce > 0 {
		event.markReceipt("pending")
		pending := workflowPending{event: event, due: now.Add(node.Debounce)}
		if declaration != nil {
			pending.node, pending.revision = node, revision
			pending.graph, pending.trace = execute, trace
		}
		if replacing && w.discardPending(node.ID, "superseded") {
			_ = w.commitDeliveries()
		}
		w.pending[node.ID] = pending
		w.mu.Unlock()
		return WorkflowExecution{EventID: event.ID, NodeID: node.ID, Action: node.Action, Origin: event.Origin, Pending: true, Started: now, Revision: revision}, nil
	}
	w.admit(node, now)
	w.mu.Unlock()
	return w.run(ctx, node, event, execute, now, revision, trace)
}

// Advance runs all debounce entries whose due time has elapsed. It is safe to
// call from one scheduler loop or from concurrent callers. No timer is created.
func (w *Workflow) Advance(ctx context.Context, at time.Time, execute WorkflowExecutor) []WorkflowExecution {
	if ctx == nil || execute == nil {
		return nil
	}
	w.mu.Lock()
	now := w.observe(at)
	w.prune(now)
	var ready []string
	for id, pending := range w.pending {
		if !now.Before(pending.due) {
			ready = append(ready, id)
		}
	}
	w.mu.Unlock()
	slices.Sort(ready)
	results := make([]WorkflowExecution, 0, len(ready))
	for _, id := range ready {
		w.mu.Lock()
		// Claim only when ready to run. A newer event, pause or cancellation
		// during another action must win over an older delayed payload.
		pending, ok := w.pending[id]
		if !ok || now.Before(pending.due) || now.Before(w.cooldown[id]) || w.active >= w.limits.MaxConcurrency {
			w.mu.Unlock()
			continue
		}
		delete(w.pending, id)
		if pending.event.PersistReceipt && !w.deliveryCurrent(pending.event) {
			clear(pending.event.Payload)
			w.mu.Unlock()
			continue
		}
		pending.event.markReceipt("processing")
		node, executor := w.nodes[id], execute
		if pending.graph != nil {
			node, executor = pending.node, pending.graph
		}
		started := w.observe(at)
		w.admit(node, started)
		w.mu.Unlock()
		result, _ := w.run(ctx, node, pending.event, executor, started, pending.revision, pending.trace)
		results = append(results, result)
	}
	return results
}

func (w *Workflow) admit(node WorkflowNode, now time.Time) {
	w.active++
	if node.Cooldown > 0 {
		w.cooldown[node.ID] = now.Add(node.Cooldown)
	}
}

func (w *Workflow) run(ctx context.Context, node WorkflowNode, event WorkflowEvent, execute WorkflowExecutor, started time.Time, revision uint64, trace *[]WorkflowGraphTrace) (WorkflowExecution, error) {
	// Admission (including a durable receipt) may precede the executor. Use
	// the local clock at both ends so producer time cannot inflate latency.
	executing := w.now()
	finished, result := runWorkflowAction(ctx, node, event, execute, started, w.now, w.limits.MaxAttempts)
	result.ElapsedUS = max(0, finished.Sub(executing).Microseconds())
	result.Finished = finished
	result.Revision = revision
	result.Origin = event.Origin
	result.auditID = event.AuditID
	if event.At.Before(started) {
		result.Received = event.At
	}
	if trace != nil {
		result.Trace = slices.Clone(*trace)
	}
	w.mu.Lock()
	w.active--
	if result.Success {
		event.markReceipt("succeeded")
	} else {
		event.markReceipt("failed")
	}
	var err error
	if event.PersistReceipt {
		if w.deliveryCurrent(event) {
			err = w.commitDeliveries()
		} else {
			err = ErrWorkflowReceipt
		}
		if err != nil {
			event.markReceipt("uncertain")
		}
	}
	w.appendHistory(result)
	w.mu.Unlock()
	return result, err
}

func runWorkflowAction(parent context.Context, node WorkflowNode, event WorkflowEvent, execute WorkflowExecutor, started time.Time, now func() time.Time, maxAttempts int) (time.Time, WorkflowExecution) {
	result := WorkflowExecution{EventID: event.ID, NodeID: node.ID, Action: node.Action, Attempts: 0, Started: started}
	attempts := node.Attempts
	if attempts == 0 {
		attempts = maxAttempts
	}
	var last error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := parent.Err(); err != nil {
			last = err
			break
		}
		ctx, cancel := context.WithTimeout(parent, node.Timeout)
		err := execute(ctx, node, event)
		cancel()
		result.Attempts = attempt
		if err == nil {
			result.Success = true
			return now(), result
		}
		last = err
	}
	if last != nil {
		result.Error = last.Error()
		switch {
		case errors.Is(last, context.DeadlineExceeded):
			result.interruption = "deadline"
		case errors.Is(last, context.Canceled):
			result.interruption = "canceled"
		}
	}
	if result.Attempts >= attempts {
		result.Error = fmt.Errorf("%w: %s", ErrWorkflowAttempts, result.Error).Error()
	}
	return now(), result
}

func (w *Workflow) appendHistory(result WorkflowExecution) {
	if len(w.history) == w.limits.MaxHistory {
		copy(w.history, w.history[1:])
		w.history = w.history[:w.limits.MaxHistory-1]
	}
	result.Trace = slices.Clone(result.Trace)
	w.history = append(w.history, result)
}

func (w *Workflow) History() []WorkflowExecution {
	w.mu.Lock()
	defer w.mu.Unlock()
	result := slices.Clone(w.history)
	for i := range result {
		result[i].Trace = slices.Clone(result[i].Trace)
	}
	return result
}

func (w *Workflow) observe(at time.Time) time.Time {
	if at.IsZero() {
		at = w.now()
	}
	return at
}

func (w *Workflow) rememberEvent(entry *workflowSeen) {
	w.seen[entry.key] = entry
	heap.Push(&w.expiring, entry)
	if entry.key[0] == scopedEventPrefix[0] {
		w.scoped++
	}
}

func (w *Workflow) prune(now time.Time) {
	for id, until := range w.cooldown {
		if !now.Before(until) {
			delete(w.cooldown, id)
		}
	}
	for len(w.expiring) != 0 && !now.Before(w.expiring[0].expires) {
		item := heap.Pop(&w.expiring).(*workflowSeen)
		delete(w.seen, item.key)
		switch item.key[0] {
		case 0:
			delete(w.deliveries.entries, item.key)
		case scopedEventPrefix[0]:
			w.scoped--
		}
	}
}

func cloneWorkflowEvent(event WorkflowEvent, at time.Time) WorkflowEvent {
	event.At = at
	event.ID = strings.Clone(event.ID)
	event.NodeID = strings.Clone(event.NodeID)
	event.Payload = append([]byte(nil), event.Payload...)
	return event
}

func workflowToken(value string) bool {
	if len(value) == 0 || len(value) > 128 || value == "." || value == ".." {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}
