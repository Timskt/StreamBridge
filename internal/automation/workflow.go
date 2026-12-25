package automation

import (
	"context"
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
	ErrWorkflowHistory     = errors.New("workflow execution history limit reached")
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
}

// WorkflowExecutor performs one bounded action. It must respect ctx and should
// return a stable error for retryable failures. It must not call back into the
// same Workflow while holding an external lock.
type WorkflowExecutor func(context.Context, WorkflowNode, WorkflowEvent) error

type WorkflowExecution struct {
	EventID  string    `json:"event_id"`
	NodeID   string    `json:"node_id"`
	Action   string    `json:"action"`
	Pending  bool      `json:"pending"`
	Success  bool      `json:"success"`
	Attempts int       `json:"attempts"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"`
	Error    string    `json:"error,omitempty"`
}

type workflowPending struct {
	event WorkflowEvent
	due   time.Time
}

type workflowSeen struct {
	expires time.Time
}

// Workflow is a concurrency-safe, synchronous workflow arbiter. Immediate
// actions run in Trigger. Debounced actions are stored once per node and run
// from Advance. All maps and histories are bounded by WorkflowLimits.
type Workflow struct {
	mu       sync.Mutex
	limits   WorkflowLimits
	now      func() time.Time
	nodes    map[string]WorkflowNode
	pending  map[string]workflowPending
	seen     map[string]workflowSeen
	cooldown map[string]time.Time
	history  []WorkflowExecution
	active   int
}

func NewWorkflow(limits WorkflowLimits, now func() time.Time) (*Workflow, error) {
	if limits.MaxNodes <= 0 || limits.MaxHistory <= 0 || limits.MaxConcurrency <= 0 || limits.MaxAttempts <= 0 || limits.MaxPayloadBytes < 0 || limits.DedupWindow <= 0 {
		return nil, ErrWorkflowLimits
	}
	if now == nil {
		now = time.Now
	}
	return &Workflow{limits: limits, now: now, nodes: make(map[string]WorkflowNode), pending: make(map[string]workflowPending), seen: make(map[string]workflowSeen), cooldown: make(map[string]time.Time)}, nil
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
	delete(w.pending, id)
	delete(w.cooldown, id)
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
// Workflow intentionally does not create timers, so a caller controls when
// pending work is released.
func (w *Workflow) PendingCount() int {
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.pending)
}

// Trigger accepts an event and either executes it synchronously or stores the
// trailing edge of a debounce window. Duplicate IDs within DedupWindow are
// rejected before an action can run twice.
func (w *Workflow) Trigger(ctx context.Context, event WorkflowEvent, execute WorkflowExecutor) (WorkflowExecution, error) {
	if execute == nil || ctx == nil || !workflowToken(event.ID) || len(event.Payload) > w.limits.MaxPayloadBytes {
		if len(event.Payload) > w.limits.MaxPayloadBytes {
			return WorkflowExecution{}, ErrWorkflowPayload
		}
		return WorkflowExecution{}, ErrWorkflowNode
	}
	w.mu.Lock()
	now := w.observe(event.At)
	w.prune(now)
	node, ok := w.nodes[event.NodeID]
	if !ok || !workflowToken(event.NodeID) {
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowNode
	}
	if node.Debounce == 0 && w.active >= w.limits.MaxConcurrency {
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowConcurrency
	}
	if prior, exists := w.seen[event.ID]; exists && now.Before(prior.expires) {
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowDuplicate
	}
	if until := w.cooldown[node.ID]; !until.IsZero() && now.Before(until) {
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowCooldown
	}
	event = cloneWorkflowEvent(event, now)
	w.seen[event.ID] = workflowSeen{expires: now.Add(w.limits.DedupWindow)}
	if node.Debounce > 0 {
		w.pending[node.ID] = workflowPending{event: event, due: now.Add(node.Debounce)}
		w.mu.Unlock()
		return WorkflowExecution{EventID: event.ID, NodeID: node.ID, Action: node.Action, Pending: true, Started: now}, nil
	}
	w.active++
	if node.Cooldown > 0 {
		w.cooldown[node.ID] = now.Add(node.Cooldown)
	}
	w.mu.Unlock()
	finished, result := runWorkflowAction(ctx, node, event, execute, now, w.now, w.limits.MaxAttempts)
	w.mu.Lock()
	w.active--
	result.Finished = finished
	w.appendHistory(result)
	w.mu.Unlock()
	return result, nil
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
	ready := make([]workflowPending, 0, len(w.pending))
	for id, pending := range w.pending {
		if !now.Before(pending.due) {
			ready = append(ready, pending)
			delete(w.pending, id)
		}
	}
	w.mu.Unlock()
	results := make([]WorkflowExecution, 0, len(ready))
	for _, pending := range ready {
		result, err := w.executeAccepted(ctx, pending.event, execute, now)
		if err == nil {
			results = append(results, result)
		} else if errors.Is(err, ErrWorkflowConcurrency) || errors.Is(err, ErrWorkflowCooldown) {
			w.mu.Lock()
			w.pending[pending.event.NodeID] = pending
			w.mu.Unlock()
		}
	}
	return results
}

func (w *Workflow) executeAccepted(ctx context.Context, event WorkflowEvent, execute WorkflowExecutor, now time.Time) (WorkflowExecution, error) {
	w.mu.Lock()
	node, ok := w.nodes[event.NodeID]
	if !ok {
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowNode
	}
	if until := w.cooldown[node.ID]; !until.IsZero() && now.Before(until) {
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowCooldown
	}
	if w.active >= w.limits.MaxConcurrency {
		w.mu.Unlock()
		return WorkflowExecution{}, ErrWorkflowConcurrency
	}
	w.active++
	if node.Cooldown > 0 {
		w.cooldown[node.ID] = now.Add(node.Cooldown)
	}
	w.mu.Unlock()
	finished, result := runWorkflowAction(ctx, node, event, execute, now, w.now, w.limits.MaxAttempts)
	w.mu.Lock()
	w.active--
	result.Finished = finished
	w.appendHistory(result)
	w.mu.Unlock()
	return result, nil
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
	w.history = append(w.history, result)
}

func (w *Workflow) History() []WorkflowExecution {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]WorkflowExecution(nil), w.history...)
}

func (w *Workflow) observe(at time.Time) time.Time {
	if at.IsZero() {
		at = w.now()
	}
	return at
}

func (w *Workflow) prune(now time.Time) {
	for id, item := range w.seen {
		if !now.Before(item.expires) {
			delete(w.seen, id)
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
