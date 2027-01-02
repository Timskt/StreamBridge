//go:build !lite && !liteweb

package editor

import (
	"crypto/rand"
	"slices"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

const (
	workflowHistoryCount         = 64
	workflowHistoryLimit         = 128 << 10
	workflowHistoryFlushInterval = 5 * time.Second
	workflowHistoryRetryInterval = 30 * time.Second
)

// Write only a projection of the graph execution. The generated record ID
// replaces the event ID. Receipts, free-form errors and event values stay out.
type workflowHistoryRecord struct {
	ID        string                 `json:"id"`
	Graph     string                 `json:"graph"`
	Revision  uint64                 `json:"revision"`
	Saved     time.Time              `json:"revision_saved"`
	At        time.Time              `json:"at"`
	Finished  time.Time              `json:"finished"`
	ExpiresAt time.Time              `json:"expires_at"`
	Origin    string                 `json:"origin"`
	Success   bool                   `json:"success"`
	Steps     []workflowHistoryStep  `json:"steps,omitempty"`
	Schedule  *workflowHistorySample `json:"schedule_sample,omitempty"`
}

type workflowHistoryStep struct {
	ID       string `json:"id"`
	Outcome  string `json:"outcome"`
	Line     int    `json:"line,omitempty"`
	Attempts int    `json:"attempts,omitempty"`
}

type workflowHistorySample struct {
	ExpiresAt   time.Time `json:"expires_at"`
	At          int64     `json:"at"`
	Date        string    `json:"date,omitempty"`
	ScheduledAt *int64    `json:"scheduled_at,omitempty"`
	CatchUp     *bool     `json:"catch_up,omitempty"`
	Previous    uint32    `json:"previous,omitempty"`
	FailedAt    string    `json:"failed_at,omitempty"`
}

// Protected by Server.workflowMu. Only a live Standard gateway uses the
// archive. The expiry timer exists only while records remain.
type workflowHistoryStore struct {
	records []workflowHistoryRecord
	disk    *workflowHistoryDisk
	flushAt time.Time
	wakeAt  time.Time
	timer   *time.Timer
	running bool
	state   string
}

type workflowHistoryDiskState struct {
	Schema  int                     `json:"schema"`
	Records []workflowHistoryRecord `json:"records"`
}

type workflowHistoryView struct {
	ID        string                          `json:"id"`
	Graph     string                          `json:"graph"`
	Revision  uint64                          `json:"revision"`
	At        time.Time                       `json:"at"`
	Finished  time.Time                       `json:"finished"`
	ExpiresAt time.Time                       `json:"expires_at"`
	Origin    string                          `json:"origin"`
	Success   bool                            `json:"success"`
	Trace     []automation.WorkflowGraphTrace `json:"trace,omitempty"`
	Replay    *workflowReplayRef              `json:"replay,omitempty"`
}

func (s *Server) startWorkflowHistoryLocked() {
	s.workflowHistory.running = true
	s.restrictWorkflowHistoryLocked(s.workflowGraphs)
}

func (s *Server) stopWorkflowHistory() {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	history := &s.workflowHistory
	history.running = false
	if history.timer != nil {
		history.timer.Stop()
		history.timer = nil
	}
	history.wakeAt = time.Time{}
	if !history.flushAt.IsZero() || history.state == "write_failed" {
		s.commitWorkflowHistoryLocked()
	}
	if history.disk != nil {
		history.disk.close()
		history.disk = nil
	}
	history.records = nil
}

func workflowHistoryOrigin(origin string) bool {
	switch origin {
	case "manual", "http", "mqtt", "interval", "calendar", "calendar_interval", "alert":
		return true
	}
	return false
}

func workflowHistoryOutcome(outcome string) bool {
	switch outcome {
	case "completed", "queued", "failed", "missing_value", "matched", "unmatched":
		return true
	}
	return false
}

func (s *Server) retainWorkflowExecution(graph, active workflowGraphDefinition, origin string, replay workflowReplaySample, trace []automation.WorkflowGraphTrace, success bool) {
	history := &s.workflowHistory
	if !history.running || history.disk == nil || !workflowHistoryOrigin(origin) {
		return
	}
	now := time.Now().UTC()
	expires := replay.At.Add(time.Duration(min(graph.HistoryTTLSeconds, active.HistoryTTLSeconds)) * time.Second)
	if !now.Before(expires) || replay.At.After(now) {
		return
	}
	record := workflowHistoryRecord{
		ID: rand.Text(), Graph: graph.ID, Revision: replay.Revision, Saved: s.workflowGraphs.savedAt(replay.Revision),
		At: replay.At.UTC(), Finished: now, ExpiresAt: expires.UTC(), Origin: origin, Success: success,
	}
	if record.Saved.IsZero() {
		return
	}
	if len(trace) != 0 {
		record.Steps = make([]workflowHistoryStep, 0, len(trace))
		for _, step := range trace {
			record.Steps = append(record.Steps, workflowHistoryStep{step.ID, step.Outcome, step.Line, step.Attempts})
		}
	}
	if graph.PersistScheduleSamples && active.PersistScheduleSamples {
		record.Schedule = captureWorkflowScheduleSample(graph, origin, replay, expires, now)
	}
	if keep, _ := record.restrict(s.workflowGraphs, now); !keep {
		return
	}
	history.records = append(history.records, record)
	if len(history.records) > workflowHistoryCount {
		history.records = slices.Delete(history.records, 0, 1)
	}
	if history.flushAt.IsZero() {
		history.flushAt = now.Add(workflowHistoryFlushInterval)
	}
	s.scheduleWorkflowHistoryLocked()
}

func (s *workflowGraphState) savedAt(revision uint64) time.Time {
	if s.Current.Revision == revision {
		return s.Current.Saved
	}
	for _, archived := range s.History {
		if archived.Revision == revision {
			return archived.Saved
		}
	}
	return time.Time{}
}

// Cutoffs can only be shortened. Both the original and current revision must
// allow retention, even if publication happened while the action was running.
func (record *workflowHistoryRecord) restrict(state *workflowGraphState, now time.Time) (keep, changed bool) {
	graph := state.graphAt(record.Graph, record.Revision)
	if graph == nil || record.Saved.IsZero() || !state.savedAt(record.Revision).Equal(record.Saved) || record.At.After(now) || record.Finished.After(now) {
		return false, true
	}
	retention, replay := record.policy(state, graph)
	deadline := minWorkflowDeadline(record.ExpiresAt, record.At, retention)
	if !deadline.After(now) {
		return false, true
	}
	changed = !deadline.Equal(record.ExpiresAt)
	record.ExpiresAt = deadline
	sample := record.Schedule
	if sample == nil {
		return true, changed
	}
	if replay == 0 || !sample.valid(*graph, record.Origin, record.At) {
		record.Schedule = nil
		return true, true
	}
	deadline = minWorkflowDeadline(sample.ExpiresAt, record.At, replay)
	if record.ExpiresAt.Before(deadline) {
		deadline = record.ExpiresAt
	}
	if !deadline.After(now) {
		record.Schedule = nil
		return true, true
	}
	changed = changed || !deadline.Equal(sample.ExpiresAt)
	sample.ExpiresAt = deadline
	return true, changed
}

// Inspect intervening definitions too, so an opt-out saved while the gateway
// was stopped cannot resurrect records when retention is later re-enabled.
func (record *workflowHistoryRecord) policy(state *workflowGraphState, original *workflowGraphDefinition) (int, int) {
	retention, replay := original.HistoryTTLSeconds, original.ReplayTTLSeconds
	retainSample := original.PersistScheduleSamples
	for i := -1; i < len(state.History); i++ {
		revision := state.Current
		if i >= 0 {
			revision = state.History[i]
		}
		if revision.Revision <= record.Revision {
			break
		}
		graph := findWorkflowGraph(revision.Graphs, record.Graph)
		if graph == nil || graph.HistoryTTLSeconds == 0 {
			return 0, 0
		}
		retention = min(retention, graph.HistoryTTLSeconds)
		retainSample = retainSample && graph.PersistScheduleSamples
		replay = min(replay, graph.ReplayTTLSeconds)
	}
	if !retainSample {
		replay = 0
	}
	return retention, replay
}

func (s *Server) restrictWorkflowHistoryLocked(state *workflowGraphState) {
	history := &s.workflowHistory
	if !history.running || state == nil {
		return
	}
	enabled := slices.ContainsFunc(state.Current.Graphs, func(graph workflowGraphDefinition) bool { return graph.HistoryTTLSeconds > 0 })
	if history.disk == nil {
		if !enabled && workflowDiskAbsent(workflowHistoryPath(s.path)) {
			history.state = "disabled"
			return
		}
		disk, records, err := openWorkflowHistory(s.path)
		if err != nil {
			history.state = "unavailable"
			return
		}
		history.disk, history.records = disk, records
		history.state = "ready"
	}
	now := time.Now()
	changed := false
	for i := len(history.records) - 1; i >= 0; i-- {
		keep, update := history.records[i].restrict(state, now)
		if !keep {
			history.records = slices.Delete(history.records, i, i+1)
		}
		changed = changed || update
	}
	if changed || !history.flushAt.IsZero() && !history.flushAt.After(now) {
		s.commitWorkflowHistoryLocked()
	}
	if !enabled && history.state != "write_failed" {
		history.disk.close()
		history.disk, history.records = nil, nil
		history.state = "disabled"
	}
	s.scheduleWorkflowHistoryLocked()
}

func (s *Server) scheduleWorkflowHistoryLocked() {
	history := &s.workflowHistory
	next := history.flushAt
	for _, record := range history.records {
		deadline := record.ExpiresAt
		if record.Schedule != nil && record.Schedule.ExpiresAt.Before(deadline) {
			deadline = record.Schedule.ExpiresAt
		}
		if next.IsZero() || deadline.Before(next) {
			next = deadline
		}
	}
	if next.Equal(history.wakeAt) {
		return
	}
	if history.timer != nil {
		history.timer.Stop()
		history.timer = nil
	}
	history.wakeAt = next
	if next.IsZero() {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(time.Until(next), func() {
		s.workflowMu.Lock()
		defer s.workflowMu.Unlock()
		if history.timer == timer {
			history.timer = nil
			history.wakeAt = time.Time{}
			s.restrictWorkflowHistoryLocked(s.workflowGraphs)
		}
	})
	history.timer = timer
}

func (s *Server) commitWorkflowHistoryLocked() {
	history := &s.workflowHistory
	history.flushAt = time.Time{}
	if err := history.disk.write(&history.records); err != nil {
		history.state = "write_failed"
		if history.running {
			history.flushAt = time.Now().Add(workflowHistoryRetryInterval)
		}
		return
	}
	history.state = "ready"
}

func (s *Server) workflowHistoryView() (string, any) {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	history := &s.workflowHistory
	if !history.running || s.workflowGraphs == nil {
		return "", nil
	}
	now := time.Now()
	result := make([]workflowHistoryView, 0, len(history.records))
	for i := len(history.records) - 1; i >= 0; i-- {
		record := &history.records[i]
		if !record.ExpiresAt.After(now) {
			continue
		}
		view := workflowHistoryView{ID: record.ID, Graph: record.Graph, Revision: record.Revision, At: record.At, Finished: record.Finished,
			ExpiresAt: record.ExpiresAt, Origin: record.Origin, Success: record.Success, Trace: record.trace(s.workflowGraphs)}
		if record.Schedule != nil && record.Schedule.ExpiresAt.After(now) {
			view.Replay = record.replayRef()
		}
		result = append(result, view)
	}
	return history.state, result
}

func (record *workflowHistoryRecord) trace(state *workflowGraphState) []automation.WorkflowGraphTrace {
	graph := state.graphAt(record.Graph, record.Revision)
	if graph == nil || len(record.Steps) == 0 {
		return nil
	}
	trace := make([]automation.WorkflowGraphTrace, 0, len(record.Steps))
	for _, step := range record.Steps {
		for _, node := range graph.Nodes {
			if node.ID != step.ID {
				continue
			}
			action := node.Action
			var source string
			if node.IsScript() {
				action = "script"
			} else if node.Hysteresis != nil {
				action = "hysteresis"
			} else if node.ActionRef != nil {
				action, source = node.ActionRef.Action, node.ActionRef.Source()
			}
			trace = append(trace, automation.WorkflowGraphTrace{ID: step.ID, Outcome: step.Outcome, Action: action, ActionSource: source, Line: step.Line, Attempts: step.Attempts})
			break
		}
	}
	return trace
}

func validWorkflowHistoryRecord(record workflowHistoryRecord) bool {
	if !validWorkflowRecordID(record.ID) || !config.ValidWorkflowID(record.Graph) || record.Revision == 0 || record.Saved.IsZero() || record.At.IsZero() ||
		record.Finished.Before(record.At) || !record.ExpiresAt.After(record.Finished) || record.ExpiresAt.After(record.At.Add(workflowHistoryMaxTTL*time.Second)) ||
		!workflowHistoryOrigin(record.Origin) || len(record.Steps) > automation.WorkflowGraphMaxNodes {
		return false
	}
	for _, step := range record.Steps {
		if step.ID == "" || len(step.ID) > 48 || !workflowHistoryOutcome(step.Outcome) ||
			step.Line < 0 || step.Line > automation.WorkflowGraphMaxPayload || step.Attempts < 0 || step.Attempts > 3 {
			return false
		}
	}
	return true
}
