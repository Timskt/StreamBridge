package editor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"
)

type workflowYAMLSet struct {
	Schema string                    `json:"schema"`
	Graphs []workflowGraphDefinition `json:"graphs"`
}

type workflowSetPreview struct {
	Revision string `json:"revision"`
	File     string `json:"file"`
	Total    int    `json:"total"`
	workflowSetChanges
}

type workflowSetChanges struct {
	Added         []string `json:"added"`
	Updated       []string `json:"updated"`
	Removed       []string `json:"removed"`
	Unchanged     []string `json:"unchanged"`
	ActionChanged []string `json:"action_changed,omitempty"`
}

type workflowRestorePreview struct {
	Revision      string   `json:"revision"`
	Restore       string   `json:"restore_revision"`
	Activated     []string `json:"activated"`
	Paused        []string `json:"paused"`
	ScriptChanged []string `json:"script_changed"`
	workflowSetChanges
}

func (s *workflowGraphState) archivedRevision(revision uint64) *workflowGraphRevision {
	for i := range s.History {
		if s.History[i].Revision == revision {
			return &s.History[i]
		}
	}
	return nil
}

func (s *Server) previewWorkflowRestore(w http.ResponseWriter, command workflowGraphCommand) {
	if command.Revision == nil || command.RestoreRevision == 0 || command.Graph != nil || command.ID != "" || command.EventID != "" || command.Payload != nil {
		fail(w, http.StatusBadRequest, "请提供当前工作流版本和要恢复的历史版本")
		return
	}
	if !s.workflowSimulateMu.TryLock() {
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "已有工作流在预检或模拟")
		return
	}
	defer s.workflowSimulateMu.Unlock()
	s.workflowMu.Lock()
	state, ok := s.workflowRevisionLocked(w, *command.Revision)
	s.workflowMu.Unlock()
	if !ok {
		return
	}
	archived := state.archivedRevision(command.RestoreRevision)
	if archived == nil {
		fail(w, http.StatusNotFound, "工作流历史版本不存在")
		return
	}
	programs, err := compileEditorGraphs(archived.Graphs, s.availableScopes()...)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if _, _, ok := prepareWorkflowRevision(w, state, archived.Graphs, programs, false); !ok {
		return
	}
	current := state.Current.Graphs
	plan := workflowRestorePreview{
		Revision: strconv.FormatUint(state.Current.Revision, 10), Restore: strconv.FormatUint(archived.Revision, 10),
		Activated: []string{}, Paused: []string{}, ScriptChanged: []string{},
		workflowSetChanges: compareWorkflowSets(current, archived.Graphs),
	}
	for _, graph := range archived.Graphs {
		if graph.Paused {
			plan.Paused = append(plan.Paused, graph.ID)
			continue
		}
		before := findWorkflowGraph(current, graph.ID)
		if before == nil || before.Paused {
			plan.Activated = append(plan.Activated, graph.ID)
		}
	}
	for _, id := range plan.Unchanged {
		for _, node := range findWorkflowGraph(archived.Graphs, id).Nodes {
			if ref := node.ScriptRef; ref != nil && inlineWorkflowScript(findWorkflowGraph(current, ref.Workflow), ref.Node) != inlineWorkflowScript(findWorkflowGraph(archived.Graphs, ref.Workflow), ref.Node) {
				plan.ScriptChanged = append(plan.ScriptChanged, id)
				break
			}
		}
	}
	respond(w, http.StatusOK, plan)
}

// A collection file contains current graphs only. Read the runtime snapshot
// under the same lock as ordinary graph edits, then encode it outside the lock.
func (s *Server) exportWorkflowSet(w http.ResponseWriter) {
	s.workflowMu.Lock()
	state, err := s.graphStateLocked()
	s.workflowMu.Unlock()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
		return
	}
	collection := workflowYAMLSet{Schema: workflowSetSchema, Graphs: make([]workflowGraphDefinition, 0, len(state.Current.Graphs))}
	for _, graph := range state.Current.Graphs {
		graph.Paused = true
		collection.Graphs = append(collection.Graphs, graph)
	}
	yaml, err := encodeWorkflowYAML(collection, workflowSetYAMLLimit)
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "工作流集合无法导出，请检查 2 MiB 大小限制")
		return
	}
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=streambridge-workflows.yaml")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(yaml))
}

func workflowSetPlan(current workflowGraphRevision, collection workflowYAMLSet, data []byte) workflowSetPreview {
	digest := sha256.Sum256(data)
	return workflowSetPreview{
		Revision: strconv.FormatUint(current.Revision, 10), Total: len(collection.Graphs),
		File: hex.EncodeToString(digest[:]), workflowSetChanges: compareWorkflowSets(current.Graphs, collection.Graphs),
	}
}

func compareWorkflowSets(current, next []workflowGraphDefinition) workflowSetChanges {
	changes := workflowSetChanges{Added: []string{}, Updated: []string{}, Removed: []string{}, Unchanged: []string{}}
	previous := make(map[string]workflowGraphDefinition, len(current))
	for _, graph := range current {
		previous[graph.ID] = graph
	}
	for _, graph := range next {
		before, exists := previous[graph.ID]
		delete(previous, graph.ID)
		if !exists {
			changes.Added = append(changes.Added, graph.ID)
			continue
		}
		if bytes.Equal(canonicalWorkflowGraph(before), canonicalWorkflowGraph(graph)) {
			changes.Unchanged = append(changes.Unchanged, graph.ID)
			for _, node := range graph.Nodes {
				ref := node.ActionRef
				if ref != nil && sharedActionChanged(findWorkflowGraph(current, ref.Workflow), findWorkflowGraph(next, ref.Workflow), ref.Node) {
					changes.ActionChanged = append(changes.ActionChanged, graph.ID)
					break
				}
			}
		} else {
			changes.Updated = append(changes.Updated, graph.ID)
		}
	}
	for id := range previous {
		changes.Removed = append(changes.Removed, id)
	}
	sort.Strings(changes.Removed)
	return changes
}

func canonicalWorkflowGraph(graph workflowGraphDefinition) []byte {
	data, _ := json.Marshal(graph)
	return canonicalWorkflowJSON(data)
}

// Only the verb, fixed parameters, input mapping and retries are shared.
// Edits to the library's outgoing edges or triggers leave pending events alone.
func sharedActionChanged(before, after *workflowGraphDefinition, id string) bool {
	a, b := sharedWorkflowAction(before, id), sharedWorkflowAction(after, id)
	return a.Action != b.Action || a.ValuePath != b.ValuePath || a.Retries != b.Retries ||
		!bytes.Equal(a.Payload, b.Payload) && !bytes.Equal(canonicalWorkflowJSON(a.Payload), canonicalWorkflowJSON(b.Payload))
}

// Normalize object key order without converting decimal identifiers through floating point.
func canonicalWorkflowJSON(data []byte) []byte {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	_ = decoder.Decode(&value)
	canonical, _ := json.Marshal(value)
	return canonical
}

var errWorkflowSetYAML = errors.New("请检查工作流集合的 schema、graphs 字段、YAML 格式和 2 MiB 上限")

func parseWorkflowSet(data []byte, forcePaused bool, custom ...string) (workflowYAMLSet, map[string]*workflowGraphProgram, error) {
	canonical, err := readWorkflowYAMLJSON(bytes.NewReader(data), workflowSetYAMLLimit)
	if err != nil {
		return workflowYAMLSet{}, nil, errWorkflowSetYAML
	}
	return parseWorkflowSetJSON(canonical, forcePaused, custom...)
}

func parseWorkflowSetJSON(data []byte, forcePaused bool, custom ...string) (workflowYAMLSet, map[string]*workflowGraphProgram, error) {
	// A local deployment may activate graphs, but only with an explicit false.
	var input struct {
		Schema string `json:"schema"`
		Graphs []struct {
			workflowGraphDefinition
			Paused *bool `json:"paused"`
		} `json:"graphs"`
	}
	if decodeWorkflowPayload(data, &input) != nil ||
		input.Schema != workflowSetSchema || input.Graphs == nil {
		return workflowYAMLSet{}, nil, errWorkflowSetYAML
	}
	collection := workflowYAMLSet{Schema: input.Schema, Graphs: make([]workflowGraphDefinition, len(input.Graphs))}
	for i, graph := range input.Graphs {
		graph.workflowGraphDefinition.Paused = forcePaused || graph.Paused == nil || *graph.Paused
		collection.Graphs[i] = graph.workflowGraphDefinition
	}
	programs, err := compileEditorGraphs(collection.Graphs, custom...)
	return collection, programs, err
}

func (s *Server) importWorkflowSet(w http.ResponseWriter, r *http.Request) {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !sameOrigin(r) || err != nil || kind != "application/yaml" {
		fail(w, http.StatusForbidden, "仅允许工作台同源上传 YAML 工作流集合")
		return
	}
	mode := r.URL.Query().Get("set")
	if mode != "preview" && mode != "apply" {
		fail(w, http.StatusBadRequest, "工作流集合操作应为 preview 或 apply")
		return
	}
	revision, err := strconv.ParseUint(r.Header.Get("X-Workflow-Revision"), 10, 64)
	if err != nil {
		fail(w, http.StatusBadRequest, "请提供本实例当前的工作流版本")
		return
	}
	upload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, workflowSetYAMLLimit))
	if err != nil {
		fail(w, http.StatusRequestEntityTooLarge, "工作流集合上传上限为 2 MiB")
		return
	}
	collection, programs, err := parseWorkflowSet(upload, true, s.availableScopes()...)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	state, ok := s.workflowRevisionLocked(w, revision)
	if !ok {
		return
	}
	preview := workflowSetPlan(state.Current, collection, upload)
	if mode == "apply" && !strings.EqualFold(r.Header.Get("X-Workflow-File"), preview.File) {
		fail(w, http.StatusConflict, "工作流集合内容已变更，请重新校验后应用")
		return
	}
	next, data, ok := prepareWorkflowRevision(w, state, collection.Graphs, programs, true)
	if !ok {
		return
	}
	if mode == "preview" {
		respond(w, http.StatusOK, preview)
		return
	}
	if s.saveWorkflowRevision(w, next, data, "restore", "") {
		respond(w, http.StatusOK, map[string]string{"revision": strconv.FormatUint(next.Current.Revision, 10)})
	}
}
