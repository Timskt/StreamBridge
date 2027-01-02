package automation

import (
	"cmp"
	"slices"
	"strings"
)

// WorkflowMetrics has two independent windows. A storm of rejected inputs
// cannot evict completed runs, and a pending debounce counts in neither.
type WorkflowMetrics struct {
	Dedup  WorkflowDedupUsage    `json:"dedup"`
	Limit  int                   `json:"limit"`
	Runs   int                   `json:"runs"`
	NotRun int                   `json:"not_run"`
	Groups []WorkflowMetricGroup `json:"groups"`
}

type WorkflowDedupUsage struct {
	Retained    int   `json:"retained"`
	Limit       int   `json:"limit"`
	Scoped      int   `json:"scoped"`
	ScopedLimit int   `json:"scoped_limit"`
	WindowMS    int64 `json:"window_ms"`
}

type workflowMetricKey struct {
	NodeID   string `json:"node_id"`
	Revision uint64 `json:"revision,string"`
	Origin   string `json:"origin"`
}

type WorkflowMetricGroup struct {
	workflowMetricKey
	Runs     int             `json:"runs"`
	Failed   int             `json:"failed"`
	Retries  int             `json:"retries"`
	Enqueued int             `json:"enqueued"`
	Failures map[string]int  `json:"failures,omitempty"`
	NotRun   map[string]int  `json:"not_run,omitempty"`
	Timing   *WorkflowTiming `json:"timing,omitempty"`
}

type WorkflowTiming struct {
	P50US      int64 `json:"p50_us"`
	P95US      int64 `json:"p95_us"`
	P99US      int64 `json:"p99_us"`
	MaxUS      int64 `json:"max_us"`
	QueueP95US int64 `json:"queue_p95_us"`
}

type workflowNotRun struct {
	key     workflowMetricKey
	reason  string
	auditID uint64
}

// The editor uses 128 history slots. Other callers can request more history
// without making a single refused input allocate a correspondingly large ring.
const workflowMetricsWindow = 128

// Called under w.mu only after node and origin validation. Retain no event
// IDs, account names, payloads, errors or references to the original command.
func (w *Workflow) noteNotRun(event WorkflowEvent, revision uint64, reason string) {
	if w.notRun == nil {
		w.notRun = make([]workflowNotRun, 0, min(w.limits.MaxHistory, workflowMetricsWindow))
	}
	if len(w.notRun) < cap(w.notRun) {
		w.notRun = w.notRun[:len(w.notRun)+1]
	}
	slot := &w.notRun[w.notRunNext]
	if slot.key.NodeID != event.NodeID {
		slot.key.NodeID = strings.Clone(event.NodeID)
	}
	if slot.key.Origin != event.Origin {
		slot.key.Origin = strings.Clone(event.Origin)
	}
	slot.key.Revision, slot.reason = revision, reason
	slot.auditID = event.AuditID
	w.notRunNext = (w.notRunNext + 1) % cap(w.notRun)
}

// WorkflowAuditOutcome joins one admission attempt to existing scheduler
// evidence. NodeID is for mapping to a published graph position only.
type WorkflowAuditOutcome struct {
	NodeID   string `json:"-"`
	LastStep string `json:"-"`
	Revision uint64 `json:"revision,string,omitempty"`
	State    string `json:"state,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Scripts  int    `json:"scripts,omitempty"`
	Queued   int    `json:"queued,omitempty"`
}

// AuditOutcomes only reads the bounded windows. No actor or request body
// enters the scheduler, and a redelivery never inherits an earlier result.
func (w *Workflow) AuditOutcomes() map[uint64]WorkflowAuditOutcome {
	if w == nil {
		return nil
	}
	type sample struct {
		id    uint64
		trace []WorkflowGraphTrace
	}
	w.mu.Lock()
	history := w.history[max(0, len(w.history)-workflowMetricsWindow):]
	rows := make(map[uint64]WorkflowAuditOutcome, len(history)+len(w.notRun)+len(w.pending))
	for _, pending := range w.pending {
		if id := pending.event.AuditID; id != 0 {
			rows[id] = WorkflowAuditOutcome{NodeID: pending.event.NodeID, Revision: pending.revision, State: "pending"}
		}
	}
	for _, item := range w.notRun {
		if item.auditID != 0 {
			rows[item.auditID] = WorkflowAuditOutcome{NodeID: item.key.NodeID, Revision: item.key.Revision, State: "not_run", Reason: item.reason}
		}
	}
	// As in Metrics, the stored traces are immutable. Only retain the
	// references needed for counting, never event IDs or error text.
	traces := make([]sample, 0, len(history))
	for _, run := range history {
		if run.auditID == 0 {
			continue
		}
		result := WorkflowAuditOutcome{NodeID: run.NodeID, Revision: run.Revision, State: "succeeded"}
		if !run.Success {
			result.State, result.Reason = "failed", workflowFailure(run)
		}
		rows[run.auditID] = result
		if len(run.Trace) != 0 {
			traces = append(traces, sample{run.auditID, run.Trace})
		}
	}
	w.mu.Unlock()
	for _, item := range traces {
		result := rows[item.id]
		for _, step := range item.trace {
			if step.Action == "script" {
				result.Scripts++
			} else if step.Action != "" {
				result.LastStep = step.Action
			}
			if step.Outcome == "queued" {
				result.Queued++
			}
		}
		rows[item.id] = result
	}
	return rows
}

func workflowFailure(run WorkflowExecution) string {
	if run.Success {
		return ""
	}
	if run.interruption != "" {
		return run.interruption
	}
	if len(run.Trace) > 0 {
		last := run.Trace[len(run.Trace)-1]
		switch {
		case last.Outcome == "missing_value":
			return "missing_value"
		case last.Action == "script":
			return "script"
		case last.Action == "hysteresis":
			return "hysteresis"
		}
	}
	return "action"
}

// Metrics projects only the fields needed for grouping. appendHistory owns
// immutable traces. Scan their steps and sort outside the admission lock.
func (w *Workflow) Metrics() WorkflowMetrics {
	type sample struct {
		key             workflowMetricKey
		trace           []WorkflowGraphTrace
		elapsed, wait   int64
		retries         int
		failure, notRun string
	}
	limit := min(w.limits.MaxHistory, workflowMetricsWindow)
	w.mu.Lock()
	w.prune(w.now())
	history := w.history[max(0, len(w.history)-limit):]
	result := WorkflowMetrics{Limit: limit, Runs: len(history), NotRun: len(w.notRun), Groups: []WorkflowMetricGroup{}}
	result.Dedup = WorkflowDedupUsage{Retained: len(w.seen), Limit: w.limits.MaxSeenEvents,
		Scoped: w.scoped, ScopedLimit: w.scopedLimit(), WindowMS: w.limits.DedupWindow.Milliseconds()}
	samples := make([]sample, 0, len(history)+len(w.notRun))
	for _, run := range history {
		point := sample{key: workflowMetricKey{run.NodeID, run.Revision, run.Origin},
			trace: run.Trace, elapsed: run.ElapsedUS, retries: max(0, run.Attempts-1), failure: workflowFailure(run)}
		if !run.Received.IsZero() {
			point.wait = max(0, run.Started.Sub(run.Received).Microseconds())
		}
		samples = append(samples, point)
	}
	for _, event := range w.notRun {
		samples = append(samples, sample{key: event.key, notRun: event.reason})
	}
	w.mu.Unlock()
	slices.SortFunc(samples, func(a, b sample) int {
		return cmp.Or(cmp.Compare(a.key.NodeID, b.key.NodeID), cmp.Compare(b.key.Revision, a.key.Revision), cmp.Compare(a.key.Origin, b.key.Origin))
	})
	var elapsed, waits [workflowMetricsWindow]int64
	for len(samples) > 0 {
		group := WorkflowMetricGroup{workflowMetricKey: samples[0].key}
		for len(samples) > 0 && samples[0].key == group.workflowMetricKey {
			point := samples[0]
			samples = samples[1:]
			if point.notRun != "" {
				if group.NotRun == nil {
					group.NotRun = make(map[string]int)
				}
				group.NotRun[point.notRun]++
				continue
			}
			if point.failure != "" {
				if group.Failures == nil {
					group.Failures = make(map[string]int)
				}
				group.Failed++
				group.Failures[point.failure]++
			}
			elapsed[group.Runs], waits[group.Runs] = point.elapsed, point.wait
			group.Runs++
			group.Retries += point.retries
			for _, step := range point.trace {
				group.Retries += max(0, step.Attempts-1)
				if step.Outcome == "queued" {
					group.Enqueued++
				}
			}
		}
		if group.Runs > 0 {
			group.Timing = workflowTiming(elapsed[:group.Runs], waits[:group.Runs])
		}
		result.Groups = append(result.Groups, group)
	}
	return result
}

func workflowTiming(elapsed, waits []int64) *WorkflowTiming {
	slices.Sort(elapsed)
	slices.Sort(waits)
	// Nearest rank, including the largest value for short windows.
	index := func(p int) int { return (len(elapsed)*p - 1) / 100 }
	return &WorkflowTiming{P50US: elapsed[index(50)], P95US: elapsed[index(95)], P99US: elapsed[index(99)],
		MaxUS: elapsed[len(elapsed)-1], QueueP95US: waits[index(95)]}
}
