package editor

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
)

const (
	workflowReplayCount  = 32
	workflowReplayBytes  = 256 << 10
	workflowReplayMaxTTL = 600
)

// A sample is available only to the original graph revision's dry runner.
// Metadata can be shown in history. The payload is never serialized by the API.
type workflowReplayRef struct {
	ID        string    `json:"id"`
	EventID   string    `json:"event_id,omitempty"`
	RecordID  string    `json:"record_id,omitempty"`
	Revision  uint64    `json:"revision"`
	At        time.Time `json:"at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type workflowReplaySample struct {
	workflowReplayRef
	payload            []byte
	previous           uint32
	hysteresisFailedAt string
}

type workflowReplayLog struct {
	mu       sync.Mutex
	samples  []workflowReplaySample
	bytes    int
	timer    *time.Timer
	closed   bool
	attached bool
}

func (l *workflowReplayLog) add(ctx context.Context, sample workflowReplaySample) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || len(sample.payload) > workflowRequestLimit || !time.Now().Before(sample.ExpiresAt) {
		return
	}
	if !l.attached && ctx != nil {
		l.attached = true
		context.AfterFunc(ctx, l.close)
	}
	l.prune(time.Now())
	for len(l.samples) >= workflowReplayCount || l.bytes+len(sample.payload) > workflowReplayBytes {
		l.remove(0)
	}
	sample.payload = bytes.Clone(sample.payload)
	l.samples = append(l.samples, sample)
	l.bytes += len(sample.payload)
	l.schedule()
}

func (l *workflowReplayLog) close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	for len(l.samples) > 0 {
		l.remove(len(l.samples) - 1)
	}
	l.schedule()
}

func (l *workflowReplayLog) lookup(id, eventID string, revision uint64) (workflowReplaySample, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(time.Now())
	for _, sample := range l.samples {
		if sample.ID == id && sample.EventID == eventID && sample.Revision == revision {
			sample.payload = bytes.Clone(sample.payload)
			return sample, true
		}
	}
	return workflowReplaySample{}, false
}

func (l *workflowReplayLog) refs() []workflowReplayRef {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(time.Now())
	result := make([]workflowReplayRef, len(l.samples))
	for i, sample := range l.samples {
		result[i] = sample.workflowReplayRef
	}
	return result
}

// Deletion, opt-out and revision eviction revoke retained samples immediately.
// A shorter TTL applies to existing events, a longer TTL never extends them.
func (l *workflowReplayLog) restrict(state *workflowGraphState) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.samples) - 1; i >= 0; i-- {
		sample := &l.samples[i]
		active := state.graphAt(sample.ID, state.Current.Revision)
		if active == nil || active.ReplayTTLSeconds == 0 || state.graphAt(sample.ID, sample.Revision) == nil {
			l.remove(i)
			continue
		}
		deadline := sample.At.Add(time.Duration(active.ReplayTTLSeconds) * time.Second)
		if deadline.Before(sample.ExpiresAt) {
			sample.ExpiresAt = deadline
		}
	}
	l.prune(time.Now())
	l.schedule()
}

func (s *workflowGraphState) graphsAt(revision uint64) []workflowGraphDefinition {
	if revision == s.Current.Revision {
		return s.Current.Graphs
	}
	for _, archived := range s.History {
		if archived.Revision == revision {
			return archived.Graphs
		}
	}
	return nil
}

func (s *workflowGraphState) graphAt(id string, revision uint64) *workflowGraphDefinition {
	return findWorkflowGraph(s.graphsAt(revision), id)
}

func findWorkflowGraph(graphs []workflowGraphDefinition, id string) *workflowGraphDefinition {
	for i := range graphs {
		if graphs[i].ID == id {
			return &graphs[i]
		}
	}
	return nil
}

func (l *workflowReplayLog) remove(index int) {
	l.bytes -= len(l.samples[index].payload)
	clear(l.samples[index].payload)
	l.samples = slices.Delete(l.samples, index, index+1)
}

func (l *workflowReplayLog) prune(now time.Time) {
	for i := len(l.samples) - 1; i >= 0; i-- {
		if !now.Before(l.samples[i].ExpiresAt) {
			l.remove(i)
		}
	}
}

// One expiry timer per non-empty log. No polling or per-event goroutines.
func (l *workflowReplayLog) schedule() {
	if len(l.samples) == 0 {
		if l.timer != nil {
			l.timer.Stop()
			l.timer = nil
		}
		l.samples = nil
		return
	}
	deadline := l.samples[0].ExpiresAt
	for _, sample := range l.samples[1:] {
		if sample.ExpiresAt.Before(deadline) {
			deadline = sample.ExpiresAt
		}
	}
	if l.timer != nil {
		l.timer.Reset(time.Until(deadline))
		return
	}
	l.timer = time.AfterFunc(time.Until(deadline), func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.prune(time.Now())
		l.schedule()
	})
}

func (s *Server) replayWorkflow(w http.ResponseWriter, ctx context.Context, command workflowGraphCommand) {
	if command.Revision == nil || (command.EventID == "") == (command.RecordID == "") || command.RecordID != "" && !validWorkflowRecordID(command.RecordID) ||
		command.Payload != nil || command.Graph != nil || command.Step != nil || command.RestoreRevision != 0 || !config.ValidWorkflowID(command.ID) {
		fail(w, http.StatusBadRequest, "回放需要工作流、版本以及事件或保留记录的标识")
		return
	}
	s.workflowMu.Lock()
	state, err := s.graphStateLocked()
	if err != nil {
		s.workflowMu.Unlock()
		fail(w, http.StatusServiceUnavailable, "工作流暂不可用")
		return
	}
	graphs := state.graphsAt(*command.Revision)
	graph := findWorkflowGraph(graphs, command.ID)
	var sample workflowReplaySample
	var found bool
	if command.RecordID != "" {
		sample, found = s.workflowHistoryReplayLocked(command.ID, command.RecordID, *command.Revision)
	} else {
		sample, found = s.workflowInput.replay.lookup(command.ID, command.EventID, *command.Revision)
	}
	s.workflowMu.Unlock()
	if !found || graph == nil {
		fail(w, http.StatusNotFound, "回放样本已到期、已清除或版本已淘汰")
		return
	}
	defer clear(sample.payload)
	program, err := compileEditorGraph(newWorkflowCompiler(graphs), *graph, s.availableScopes())
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "该版本无法回放")
		return
	}
	trace, err := program.WalkWithHysteresis(ctx, sample.payload, sample.At, s.validateWorkflowStep, func(id string, _ automation.WorkflowHysteresis, _ automation.WorkflowHysteresisZone) (bool, error) {
		if id == sample.hysteresisFailedAt {
			return false, errWorkflowHysteresis
		}
		return sample.previous&program.hysteresisBits[id] != 0, nil
	})
	auditWorkflowCheck(w, err)
	respond(w, http.StatusOK, map[string]any{"trace": trace, "valid": err == nil, "side_effects": false, "replay": sample.workflowReplayRef})
}

func (s *Server) validateWorkflowStep(node automation.GraphNode, payload []byte) error {
	return validateWorkflowAction(node.Action, payload, s.availableScopes()...)
}

func (s *Server) debugWorkflowStep(w http.ResponseWriter, ctx context.Context, command workflowGraphCommand, at time.Time) {
	if command.Step == nil || command.Graph != nil || command.EventID != "" || command.RestoreRevision != 0 ||
		command.Step.ActionRef == nil && (command.ID != "" || command.Revision != nil) {
		fail(w, http.StatusBadRequest, "单步调试需要一个步骤和可选样本")
		return
	}
	node := *command.Step
	if node.ActionRef != nil && !config.ValidWorkflowID(command.ID) {
		fail(w, http.StatusBadRequest, "调试复用动作须填写当前工作流 ID")
		return
	}
	compiler, err := s.workflowDraftCompiler([]automation.GraphNode{node})
	if err != nil {
		fail(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	if node.ActionRef != nil {
		if command.Revision != nil && *command.Revision != compiler.revision {
			s.workflowError(w, errWorkflowRevision)
			return
		}
		node, err = compiler.bindAction(command.ID, node)
		if err != nil {
			fail(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
	}
	if err := validateWorkflowDeclaration(node, s.availableScopes()...); err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	for id := range command.InitialHot {
		if node.Hysteresis == nil || id != node.ID {
			fail(w, http.StatusBadRequest, "初始状态只能指定正在调试的滞回步骤")
			return
		}
	}
	debug, trace, err := compiler.DebugNode(ctx, node, workflowEventPayload(command.Payload), at, s.validateWorkflowStep, command.InitialHot[node.ID])
	if errors.Is(err, automation.ErrWorkflowGraph) || errors.Is(err, automation.ErrWorkflowNode) {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	auditWorkflowCheck(w, err)
	respond(w, http.StatusOK, map[string]any{"debug": debug, "trace": trace, "valid": err == nil, "side_effects": false, "sample_at": at})
}
