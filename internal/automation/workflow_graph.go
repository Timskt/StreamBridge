package automation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/jsonvalue"
)

const (
	WorkflowGraphMaxNodes   = 24
	WorkflowGraphMaxPayload = 4096
	workflowGraphEventLimit = 16 << 10
)

var (
	ErrWorkflowGraph = errors.New("invalid workflow graph")
	// Executors return this only when an action failed before taking effect.
	ErrWorkflowRetry = errors.New("workflow action temporarily unavailable")
)

// GraphNode is an action, pure event script or condition. An empty successor ends
// the branch. Action nodes may use a constant object or the entire event.
type GraphNode struct {
	ID           string                `json:"id"`
	Action       string                `json:"action,omitempty"`
	ShareAction  bool                  `json:"share_action,omitempty"`
	ActionRef    *GraphActionReference `json:"action_ref,omitempty"`
	Script       string                `json:"script,omitempty"`
	ScriptRef    *GraphScriptReference `json:"script_ref,omitempty"`
	Payload      json.RawMessage       `json:"payload,omitempty"`
	ValuePath    string                `json:"value_path,omitempty"`
	Retries      int                   `json:"retries,omitempty"`
	Next         string                `json:"next,omitempty"`
	Else         string                `json:"else,omitempty"`
	When         *GraphCondition       `json:"when,omitempty"`
	Hysteresis   *WorkflowHysteresis   `json:"hysteresis,omitempty"`
	actionSource string
}

// GraphActionReference pins the expected verb as well as both identifiers.
// A provider cannot silently change the kind of side effect at a call site.
type GraphActionReference struct {
	Workflow string `json:"workflow"`
	Node     string `json:"node"`
	Action   string `json:"action"`
}

func (ref GraphActionReference) Source() string { return ref.Workflow + "/" + ref.Node }

// BindAction materializes exactly one ordinary step from a saved definition.
// Only the identity and successor belong to the caller. The shared parameters
// are immutable until compileStep takes its private copy for the execution.
func (node GraphNode) BindAction(source GraphNode) (GraphNode, error) {
	ref := node.ActionRef
	if ref == nil || node.ShareAction || node.Action != "" || node.When != nil || node.IsScript() ||
		node.Hysteresis != nil || node.Else != "" || node.Retries != 0 || node.ValuePath != "" || len(node.Payload) != 0 {
		return GraphNode{}, errors.New("复用已共享动作只允许填写引用和下一步")
	}
	if !source.ShareAction || source.ActionRef != nil || source.ID != ref.Node || source.Action != ref.Action ||
		!workflowToken(ref.Node) || len(ref.Node) > 48 || !workflowToken(ref.Workflow) || !workflowToken(ref.Action) ||
		source.IsScript() || source.When != nil || source.Hysteresis != nil || len(source.Payload) == 0 {
		return GraphNode{}, errors.New("请检查来源动作、共享开关和动作类型，仍被复用的动作需先解除引用")
	}
	return GraphNode{ID: node.ID, Next: node.Next, Action: source.Action, Payload: source.Payload,
		ValuePath: source.ValuePath, Retries: source.Retries, actionSource: ref.Source()}, nil
}

// GraphScriptReference selects an inline script by its saved workflow and step
// identifiers. The selected node's successors and workflow triggers are ignored.
type GraphScriptReference struct {
	Workflow string `json:"workflow"`
	Node     string `json:"node"`
}

func (node GraphNode) IsScript() bool {
	return node.Script != "" || node.ScriptRef != nil
}

// GraphCondition operates on a bounded JSON Pointer into the event. The
// expression has no functions, evaluation of user code, or external access.
type GraphCondition struct {
	Path     string          `json:"path"`
	Operator string          `json:"operator"`
	Value    json.RawMessage `json:"value,omitempty"`
}

type graphStep struct {
	node           GraphNode
	valuePath      []string
	conditionPath  []string
	conditionValue any
	payload        map[string]json.RawMessage
	script         workflowScript
	hysteresis     *workflowHysteresisPlan
}

// WorkflowGraph is immutable after compilation and can be shared by active
// requests across configuration changes.
type WorkflowGraph struct {
	entry string
	steps map[string]graphStep
}

type WorkflowGraphTrace struct {
	ActionSource string `json:"action_source,omitempty"`
	Receipt      string `json:"receipt,omitempty"`
	ID           string `json:"id"`
	Action       string `json:"action,omitempty"`
	Outcome      string `json:"outcome"`
	Line         int    `json:"line,omitempty"`
	Issue        string `json:"issue,omitempty"`
	Attempts     int    `json:"attempts,omitempty"`
}

func CompileWorkflowGraph(entry string, nodes []GraphNode) (*WorkflowGraph, error) {
	return new(WorkflowGraphCompiler).Compile(entry, nodes)
}

// WorkflowGraphCompiler is local to a validation or publication. ResolveScript
// reads inline sources from one revision, and parsed programs are shared by
// identical sources within that compilation. Executors never use the resolver.
type WorkflowGraphCompiler struct {
	ResolveScript func(GraphScriptReference) (string, bool)
	scripts       map[string]workflowScript
}

func (c *WorkflowGraphCompiler) Compile(entry string, nodes []GraphNode) (*WorkflowGraph, error) {
	if len(nodes) == 0 || len(nodes) > WorkflowGraphMaxNodes {
		return nil, ErrWorkflowGraph
	}
	program := &WorkflowGraph{entry: entry, steps: make(map[string]graphStep, len(nodes))}
	scripts := 0
	for _, node := range nodes {
		if node.IsScript() {
			scripts++
			if scripts > 4 {
				return nil, fmt.Errorf("%w: 最多 4 个脚本节点", ErrWorkflowGraph)
			}
		}
		if !workflowToken(node.ID) || len(node.ID) > 48 {
			return nil, ErrWorkflowGraph
		}
		if _, exists := program.steps[node.ID]; exists {
			return nil, fmt.Errorf("%w: duplicate node", ErrWorkflowGraph)
		}
		step, err := c.compileStep(node)
		if err != nil {
			return nil, fmt.Errorf("%w: node %s: %w", ErrWorkflowGraph, node.ID, err)
		}
		program.steps[node.ID] = step
	}
	visited := make(map[string]bool, len(nodes))
	var visit func(string) error
	visit = func(id string) error {
		if id == "" {
			return nil
		}
		if done, found := visited[id]; found {
			if !done {
				return errors.New("cycle")
			}
			return nil
		}
		step, found := program.steps[id]
		if !found {
			return errors.New("missing successor")
		}
		visited[id] = false
		if err := visit(step.node.Next); err != nil {
			return err
		}
		if err := visit(step.node.Else); err != nil {
			return err
		}
		visited[id] = true
		return nil
	}
	if err := visit(entry); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrWorkflowGraph, err)
	}
	if len(visited) != len(nodes) {
		return nil, fmt.Errorf("%w: unreachable node", ErrWorkflowGraph)
	}
	return program, nil
}

func (c *WorkflowGraphCompiler) compileStep(node GraphNode) (graphStep, error) {
	if node.ActionRef != nil || node.ShareAction && (node.Action == "" || len(node.Payload) == 0) {
		return graphStep{}, errors.New("仅可共享已配置固定参数的内联动作，引用须在发布前解析")
	}
	if node.Retries < 0 || node.Retries > 2 || node.Retries > 0 && node.Action == "" {
		return graphStep{}, errors.New("仅动作节点支持 0 至 2 次重试")
	}
	step := graphStep{node: node}
	step.node.Payload = bytes.Clone(node.Payload)
	if node.Hysteresis != nil {
		if node.Action != "" || node.When != nil || node.IsScript() || node.Else != "" || len(node.Payload) != 0 || node.ValuePath != "" {
			return graphStep{}, errors.New("滞回节点仅接受滞回配置和下一步")
		}
		spec := *node.Hysteresis
		spec.High, spec.Low = bytes.Clone(spec.High), bytes.Clone(spec.Low)
		step.node.Hysteresis = &spec
		plan, err := compileWorkflowHysteresis(spec)
		step.hysteresis = plan
		return step, err
	}
	if node.IsScript() {
		if node.Action != "" || node.When != nil || node.Else != "" || len(node.Payload) != 0 || node.ValuePath != "" {
			return graphStep{}, errors.New("脚本节点仅接受脚本和下一步")
		}
		source := node.Script
		if node.ScriptRef != nil {
			if source != "" || c.ResolveScript == nil || !workflowToken(node.ScriptRef.Node) || len(node.ScriptRef.Node) > 48 {
				return graphStep{}, errors.New("脚本引用需要一个有效的内联脚本目标，不能同时写脚本")
			}
			var found bool
			source, found = c.ResolveScript(*node.ScriptRef)
			if !found {
				return graphStep{}, errors.New("未找到引用的已保存内联脚本")
			}
		}
		script, err := c.compileScript(source)
		step.script = script
		step.node.ScriptRef = nil
		return step, err
	}
	if node.When != nil {
		if node.Action != "" || len(node.Payload) != 0 || node.ValuePath != "" || node.Next == "" && node.Else == "" {
			return graphStep{}, errors.New("condition requires a successor and no action")
		}
		condition := *node.When
		condition.Value = nil
		step.node.When = &condition
		path, err := parseWorkflowPath(condition.Path)
		if err != nil {
			return graphStep{}, err
		}
		step.conditionPath = path
		switch condition.Operator {
		case "exists", "missing":
			if len(node.When.Value) != 0 {
				return graphStep{}, errors.New("operator does not take an operand")
			}
		case "eq", "ne", "gt", "gte", "lt", "lte":
			if len(node.When.Value) == 0 || len(node.When.Value) > 1024 {
				return graphStep{}, errors.New("comparison requires a bounded scalar operand")
			}
			operand, err := readWorkflowScalar(node.When.Value)
			if err != nil {
				return graphStep{}, err
			}
			if condition.Operator != "eq" && condition.Operator != "ne" {
				if _, ok := operand.(*big.Rat); !ok {
					return graphStep{}, errors.New("operator requires a number")
				}
			}
			step.conditionValue = operand
		default:
			return graphStep{}, errors.New("unknown operator")
		}
		return step, nil
	}
	if !workflowToken(node.Action) || node.Else != "" || len(node.Payload) > WorkflowGraphMaxPayload {
		return graphStep{}, errors.New("invalid action or payload")
	}
	if len(node.Payload) != 0 && (json.Unmarshal(node.Payload, &step.payload) != nil || step.payload == nil) {
		return graphStep{}, errors.New("action payload must be an object")
	}
	if node.ValuePath != "" {
		if len(node.Payload) == 0 {
			return graphStep{}, errors.New("value_path requires an action payload")
		}
		path, err := parseWorkflowPath(node.ValuePath)
		if err != nil {
			return graphStep{}, err
		}
		step.valuePath = path
	}
	return step, nil
}

func (c *WorkflowGraphCompiler) compileScript(source string) (workflowScript, error) {
	if script := c.scripts[source]; script != nil {
		return script, nil
	}
	script, err := compileWorkflowScript(source)
	if err == nil {
		if c.scripts == nil {
			c.scripts = make(map[string]workflowScript)
		}
		c.scripts[source] = script
	}
	return script, err
}

// Walk follows the same deterministic path in a simulation or an execution.
// The caller supplies either a side-effect-free validator or a bounded action
// executor. The trace stores step identifiers and outcomes, never the event.
func (g *WorkflowGraph) Walk(payload []byte, action func(GraphNode, []byte) error) ([]WorkflowGraphTrace, error) {
	return g.WalkAt(context.Background(), payload, time.Now(), action)
}

// WalkAt uses the event's admission time for freshness checks, including replay.
func (g *WorkflowGraph) WalkAt(ctx context.Context, payload []byte, at time.Time, action func(GraphNode, []byte) error) ([]WorkflowGraphTrace, error) {
	return g.walk(ctx, payload, at, action, nil, nil)
}

func (g *WorkflowGraph) WalkWithHysteresis(ctx context.Context, payload []byte, at time.Time, action func(GraphNode, []byte) error, resolve WorkflowHysteresisResolver) ([]WorkflowGraphTrace, error) {
	return g.walk(ctx, payload, at, action, nil, resolve)
}

// WorkflowSampleStep contains a caller-supplied sample's projected event,
// condition value or action arguments. It is separate from execution traces.
type WorkflowSampleStep struct {
	ID      string          `json:"id"`
	Next    string          `json:"next,omitempty"`
	Value   json.RawMessage `json:"value,omitempty"`
	Omitted bool            `json:"omitted,omitempty"`
	Shared  bool            `json:"shared,omitempty"`
}

// InspectSample follows the graph with a validator. Each retained value is
// complete JSON and their combined raw size is at most one input event.
func (g *WorkflowGraph) InspectSample(ctx context.Context, payload []byte, at time.Time, validate func(GraphNode, []byte) error, resolve WorkflowHysteresisResolver) ([]WorkflowGraphTrace, []WorkflowSampleStep, error) {
	steps := make([]WorkflowSampleStep, 0, len(g.steps))
	remaining := workflowGraphEventLimit
	trace, err := g.walk(ctx, payload, at, validate, func(result WorkflowGraphTrace, next string, value json.RawMessage) bool {
		step := WorkflowSampleStep{ID: result.ID, Next: next}
		if result.ActionSource != "" {
			// A caller-supplied draft must not echo fixed values read from a
			// saved provider. The trace identifies the origin for inspection.
			step.Shared = true
		} else if len(value) > remaining {
			step.Omitted = true
		} else {
			step.Value = bytes.Clone(value)
			remaining -= len(value)
		}
		steps = append(steps, step)
		return false
	}, resolve)
	return trace, steps, err
}

// WorkflowNodeDebug holds projected data only for a caller-supplied sample.
// Production execution and replay have no output sink for this data.
type WorkflowNodeDebug struct {
	Next   string          `json:"next,omitempty"`
	Output json.RawMessage `json:"output,omitempty"`
}

// DebugWorkflowNode deliberately does not follow successors. This also lets
// operators test one node in a draft whose other nodes are not yet connected.
func DebugWorkflowNode(ctx context.Context, node GraphNode, payload []byte, at time.Time, validate func(GraphNode, []byte) error) (WorkflowNodeDebug, []WorkflowGraphTrace, error) {
	return DebugWorkflowNodeAtState(ctx, node, payload, at, validate, false)
}

func DebugWorkflowNodeAtState(ctx context.Context, node GraphNode, payload []byte, at time.Time, validate func(GraphNode, []byte) error, initialHot bool) (WorkflowNodeDebug, []WorkflowGraphTrace, error) {
	return new(WorkflowGraphCompiler).DebugNode(ctx, node, payload, at, validate, initialHot)
}

func (c *WorkflowGraphCompiler) DebugNode(ctx context.Context, node GraphNode, payload []byte, at time.Time, validate func(GraphNode, []byte) error, initialHot bool) (WorkflowNodeDebug, []WorkflowGraphTrace, error) {
	var debug WorkflowNodeDebug
	if !workflowToken(node.ID) || len(node.ID) > 48 {
		return debug, nil, ErrWorkflowNode
	}
	step, err := c.compileStep(node)
	if err != nil {
		return debug, nil, fmt.Errorf("%w: %w", ErrWorkflowGraph, err)
	}
	program := WorkflowGraph{entry: node.ID, steps: map[string]graphStep{node.ID: step}}
	trace, err := program.walk(ctx, payload, at, validate, func(result WorkflowGraphTrace, next string, value json.RawMessage) bool {
		debug.Next = next
		if result.Action == "script" || result.Action == "hysteresis" {
			debug.Output = value
		}
		return true
	}, func(string, WorkflowHysteresis, WorkflowHysteresisZone) (bool, error) {
		return initialHot, nil
	})
	return debug, trace, err
}

func (g *WorkflowGraph) walk(ctx context.Context, payload []byte, at time.Time, action func(GraphNode, []byte) error, observe func(WorkflowGraphTrace, string, json.RawMessage) bool, resolve WorkflowHysteresisResolver) ([]WorkflowGraphTrace, error) {
	if len(payload) > workflowGraphEventLimit || !json.Valid(payload) || action == nil {
		return nil, ErrWorkflowPayload
	}
	trace := make([]WorkflowGraphTrace, 0, len(g.steps))
	for id := g.entry; id != ""; {
		if err := ctx.Err(); err != nil {
			return trace, err
		}
		step := g.steps[id]
		next := step.node.Next
		var result WorkflowGraphTrace
		var value json.RawMessage
		var stepErr error
		switch {
		case step.hysteresis != nil:
			result = WorkflowGraphTrace{ID: id, Action: "hysteresis", Outcome: "completed"}
			zone, err := step.hysteresis.evaluate(payload)
			previous := false
			if err == nil && resolve != nil {
				previous, err = resolve(id, *step.node.Hysteresis, zone)
			}
			if err != nil {
				result.Outcome, result.Issue = "failed", err.Error()
				stepErr = err
				break
			}
			payload = projectWorkflowHysteresis(payload, previous, zone)
			value = payload
		case step.script != nil:
			projected, line, err := step.script.run(ctx, payload, at)
			if err != nil {
				result = WorkflowGraphTrace{ID: id, Action: "script", Outcome: "failed", Line: line, Issue: err.Error()}
				stepErr = err
				break
			}
			payload = projected
			value = projected
			result = WorkflowGraphTrace{ID: id, Action: "script", Outcome: "completed"}
		case step.node.When != nil:
			raw, exists := workflowLookup(payload, step.conditionPath)
			outcome := "matched"
			if !step.matches(raw, exists) {
				next, outcome = step.node.Else, "unmatched"
			}
			value = raw
			result = WorkflowGraphTrace{ID: id, Outcome: outcome}
		default:
			data := payload
			if len(step.node.Payload) != 0 {
				data = step.node.Payload
			}
			if step.valuePath != nil {
				mapped, exists := workflowLookup(payload, step.valuePath)
				if !exists {
					result = WorkflowGraphTrace{ID: id, Action: step.node.Action, Outcome: "missing_value"}
					stepErr = ErrWorkflowPayload
					break
				}
				fields := make(map[string]json.RawMessage, len(step.payload)+1)
				for key, raw := range step.payload {
					fields[key] = raw
				}
				fields["value"] = mapped
				data, _ = json.Marshal(fields)
			}
			// Don't hand the shared compiled payload or condition to the executor.
			result, stepErr = step.execute(ctx, data, action)
			value = data
		}
		if stepErr != nil {
			next = ""
		}
		result.ActionSource = step.node.actionSource
		trace = append(trace, result)
		stop := observe != nil && observe(result, next, value)
		if stop || stepErr != nil {
			return trace, stepErr
		}
		id = next
	}
	return trace, nil
}

// Retry only the failing action. The parent graph's deadline includes backoff.
func (s graphStep) execute(ctx context.Context, data []byte, action func(GraphNode, []byte) error) (WorkflowGraphTrace, error) {
	node := GraphNode{ID: s.node.ID, Action: s.node.Action}
	result := WorkflowGraphTrace{ID: node.ID, Action: node.Action, Outcome: "failed"}
	for {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		result.Attempts++
		err := action(node, bytes.Clone(data))
		if err == nil {
			result.Outcome = "completed"
			return result, nil
		}
		if !errors.Is(err, ErrWorkflowRetry) || result.Attempts > s.node.Retries {
			return result, err
		}
		timer := time.NewTimer(time.Duration(result.Attempts) * 100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return result, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s graphStep) matches(raw json.RawMessage, exists bool) bool {
	switch s.node.When.Operator {
	case "exists":
		return exists
	case "missing":
		return !exists
	}
	if !exists {
		return false
	}
	value, err := readWorkflowScalar(raw)
	if err != nil {
		return false
	}
	if number, ok := value.(*big.Rat); ok {
		operand, ok := s.conditionValue.(*big.Rat)
		if !ok {
			return false
		}
		order := number.Cmp(operand)
		switch s.node.When.Operator {
		case "eq":
			return order == 0
		case "ne":
			return order != 0
		case "gt":
			return order > 0
		case "gte":
			return order >= 0
		case "lt":
			return order < 0
		case "lte":
			return order <= 0
		}
	}
	switch s.node.When.Operator {
	case "eq":
		return value == s.conditionValue
	case "ne":
		switch value.(type) {
		case nil:
			return false
		case bool:
			operand, ok := s.conditionValue.(bool)
			return ok && value != operand
		case string:
			operand, ok := s.conditionValue.(string)
			return ok && value != operand
		}
	}
	return false
}

func readWorkflowScalar(raw []byte) (any, error) {
	if len(raw) > 1024 {
		return nil, errors.New("operand is too large")
	}
	if !json.Valid(raw) {
		return nil, errors.New("invalid JSON operand")
	}
	raw = bytes.TrimSpace(raw)
	switch raw[0] {
	case 'n':
		return nil, nil
	case 't', 'f':
		return raw[0] == 't', nil
	case '"':
		var value string
		err := json.Unmarshal(raw, &value)
		return value, err
	case '[', '{':
		return nil, errors.New("expected a bounded scalar")
	default:
		if result, ok := jsonvalue.Number(string(raw)); ok {
			return result, nil
		}
	}
	return nil, errors.New("expected a bounded scalar")
}

func parseWorkflowPath(path string) ([]string, error) {
	if path == "" {
		return []string{}, nil
	}
	if len(path) > 128 || path[0] != '/' {
		return nil, errors.New("expected bounded JSON Pointer")
	}
	parts := strings.Split(path[1:], "/")
	if len(parts) > 8 {
		return nil, errors.New("path depth exceeds 8")
	}
	for i, part := range parts {
		for j := 0; j < len(part); j++ {
			if part[j] == '~' {
				if j+1 == len(part) || part[j+1] != '0' && part[j+1] != '1' {
					return nil, errors.New("invalid path escape")
				}
				j++
			}
		}
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
	}
	return parts, nil
}

func workflowLookup(raw json.RawMessage, path []string) (json.RawMessage, bool) {
	for _, key := range path {
		var fields map[string]json.RawMessage
		var value json.RawMessage
		if json.Unmarshal(raw, &fields) == nil {
			value = fields[key]
		} else {
			index, err := strconv.Atoi(key)
			if err != nil || index < 0 || strconv.Itoa(index) != key {
				return nil, false
			}
			var array []json.RawMessage
			if json.Unmarshal(raw, &array) != nil || index >= len(array) {
				return nil, false
			}
			value = array[index]
		}
		if value == nil {
			return nil, false
		}
		raw = value
	}
	return raw, true
}
