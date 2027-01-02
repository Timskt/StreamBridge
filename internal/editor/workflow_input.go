package editor

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"

	"streambridge/internal/app"
	"streambridge/internal/automation"
)

const workflowInputLimit = 16 << 10

type workflowInputStats struct {
	accepted  atomic.Uint64
	rejected  atomic.Uint64
	duplicate atomic.Uint64
	replay    workflowReplayLog
	delivery  workflowDeliveryLog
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

// Reject ambiguous IDs, nodes or payloads instead of accepting the final
// duplicate field as the identity of a different request.
func readWorkflowInput(reader io.Reader) (map[string]json.RawMessage, bool) {
	decoder := json.NewDecoder(reader)
	if start, err := decoder.Token(); err != nil || start != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage, 3)
	for decoder.More() {
		token, err := decoder.Token()
		name, ok := token.(string)
		if err != nil || !ok || fields[name] != nil || name != "event_id" && name != "node_id" && name != "payload" {
			return nil, false
		}
		var raw json.RawMessage
		if decoder.Decode(&raw) != nil {
			return nil, false
		}
		fields[name] = raw
	}
	end, err := decoder.Token()
	return fields, err == nil && end == json.Delim('}') && decoder.Decode(new(any)) == io.EOF
}

// workflowInputAPI accepts a bounded JSON event from a local automation caller
// or a trusted webhook relay. Authentication is inherited from the editor
// bearer code in ServeHTTP. It intentionally does not require Origin, while
// Host and cross-site fetch checks remain enforced by the outer handler.
// Event IDs are passed to Workflow for deduplication, cooldown, retry and
// bounded execution history. No goroutine or unbounded queue is created here.
func (s *Server) workflowInputAPI(w http.ResponseWriter, r *http.Request, account *monitorAccount) {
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
	fields, valid := readWorkflowInput(commandBody(w, r, workflowInputLimit))
	if !valid || len(r.Header.Values("X-Idempotency-Key")) > 1 {
		s.workflowInput.rejected.Add(1)
		fail(w, http.StatusBadRequest, "请检查自动化事件字段、请求大小和幂等键是否重复")
		return
	}
	var eventID, nodeID string
	if raw, exists := fields["event_id"]; exists && (json.Unmarshal(raw, &eventID) != nil || eventID == "") {
		s.workflowInput.rejected.Add(1)
		fail(w, http.StatusBadRequest, "event_id 需要非空字符串")
		return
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
	event := automation.WorkflowEvent{ID: eventID, NodeID: nodeID, Payload: payload, Origin: "http", ReceiptScope: "editor", AuditID: workflowAuditID(w)}
	var result automation.WorkflowExecution
	if account == nil {
		result, err = s.triggerWorkflowEvent(r.Context(), event)
	} else {
		id, graph := strings.CutPrefix(nodeID, "graph.")
		if !graph || !slices.Contains(account.Workflows, id) {
			s.workflowInput.rejected.Add(1)
			fail(w, http.StatusForbidden, "此账号无权触发该工作流")
			return
		}
		revision, allowed := s.integrationRevision(id, account)
		if !allowed {
			s.workflowInput.rejected.Add(1)
			fail(w, http.StatusForbidden, "请核对工作流动作及账号授权")
			return
		}
		event.ReceiptScope = "integration:" + account.ID
		result, err = s.triggerWorkflowGraph(r.Context(), event, id, &revision)
	}

	if err != nil {
		if errors.Is(err, automation.ErrWorkflowDuplicate) {
			s.workflowInput.duplicate.Add(1)
			// Keep HTTP 409 and X-Workflow-Reason for existing clients. A
			// duplicate ID alone does not prove that the action completed.
			w.Header().Set("X-Workflow-Delivery", result.DuplicateStatus)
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
	if account != nil {
		respond(w, statusCode, map[string]bool{"accepted": true, "pending": result.Pending})
		return
	}
	respond(w, statusCode, map[string]any{"execution": result, "input": s.workflowInput.snapshot().json()})
}

// Check every action, including conditional paths, before any node runs.
// Pin the revision so a concurrent edit cannot swap in a different action.
func (s *Server) integrationRevision(id string, account *monitorAccount) (uint64, bool) {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	state, err := s.graphStateLocked()
	if err != nil {
		return 0, false
	}
	revision := state.Current.Revision
	program := state.programs[id]
	return revision, program != nil && program.integration.permits(account)
}

// Cache static destinations once per compiled graph. Never cache an account
// decision: the current graph revision must be authorized on each admission.
type workflowPermissions struct {
	fixed         bool
	variables     []string
	readVariables []string
	recordings    []string
	scenes        []string
	appearances   []string
	webhooks      []string
	snapshots     []string
	mqttPublish   []string
	gbPlayback    []string
}

// A trigger grant cannot cancel a rule or submit a different event name.
func validAppearanceGrant(grant string) bool {
	parts := strings.SplitN(grant, "/", 5)
	if len(parts) < 4 {
		return false
	}
	command := app.AppearanceCommand{Source: parts[0], Filter: parts[1], Rule: parts[2], Action: parts[3]}
	if len(parts) == 5 {
		if parts[4] == "" {
			return false
		}
		command.Event = parts[4]
	}
	return command.Valid()
}

// A shared action must have a static, individually grantable destination.
// Reject ambiguous fields even for editor-triggered calls. The remaining
// verbs already use strict field sets in their destination decoders.
func shareableWorkflowAction(node automation.GraphNode) bool {
	if node.Action == "" || node.ActionRef != nil || len(node.Payload) == 0 {
		return false
	}
	switch node.Action {
	case "set_variable", workflowCollectionAction:
		if !uniqueWorkflowFields(node.Payload, workflowVariableFields(node.Action, true)) {
			return false
		}
	case "recording_trigger":
		var command workflowRecordingCommand
		if !uniqueWorkflowFields(node.Payload, map[string]bool{"source": true}) || decodeWorkflowPayload(node.Payload, &command) != nil || !validRecordingGrant(command.Source) {
			return false
		}
	case "director_scene":
		if !uniqueWorkflowFields(node.Payload, map[string]bool{"source": true, "filter": true, "action": true, "id": true, "scene": true, "mode": true, "ttl_seconds": true}) {
			return false
		}
	}
	return compileWorkflowPermissions([]automation.GraphNode{node}).fixed
}

func compileWorkflowPermissions(nodes []automation.GraphNode) workflowPermissions {
	var required workflowPermissions
	for _, node := range nodes {
		if spec := node.Hysteresis; spec != nil {
			grant := spec.Namespace + ":" + spec.Key
			if strings.Contains(spec.Namespace, ":") || !validVariableGrant(grant) {
				return workflowPermissions{}
			}
			required.variables = append(required.variables, grant)
			required.readVariables = append(required.readVariables, grant)
			continue
		}
		if node.When != nil || node.IsScript() {
			continue
		}
		switch node.Action {
		case "set_variable", workflowCollectionAction:
			destination, valid := workflowVariableDestination(node)
			if !valid || strings.Contains(destination.Namespace, ":") {
				return workflowPermissions{}
			}
			grant := defaultVariableNamespace(destination.Namespace) + ":" + destination.Key
			if !validVariableGrant(grant) {
				return workflowPermissions{}
			}
			required.variables = append(required.variables, grant)
			if node.Action == workflowCollectionAction {
				required.readVariables = append(required.readVariables, grant)
			}
		case "recording_trigger":
			var destination workflowRecordingCommand
			if decodeWorkflowPayload(node.Payload, &destination) != nil || destination.Source == "" {
				return workflowPermissions{}
			}
			required.recordings = append(required.recordings, destination.Source)
		case "director_scene":
			var command app.DirectorCommand
			if decodeWorkflowPayload(node.Payload, &command) != nil || command.Action != "trigger" || !validDirectorWorkflowCommand(command) {
				return workflowPermissions{}
			}
			grant := command.Source + "/" + command.Filter + "/" + command.Scene + "/" + command.Mode
			if !validSceneGrant(grant) {
				return workflowPermissions{}
			}
			required.scenes = append(required.scenes, grant)
		case "appearance":
			command, valid := decodeWorkflowAppearance(node.Payload)
			if node.ValuePath != "" || !valid {
				return workflowPermissions{}
			}
			grant := command.Source + "/" + command.Filter + "/" + command.Rule + "/" + command.Action
			if command.Event != "" {
				grant += "/" + command.Event
			}
			required.appearances = append(required.appearances, grant)
		case "webhook":
			command, valid := decodeWorkflowWebhook(node.Payload)
			if node.ValuePath != "" || !valid {
				return workflowPermissions{}
			}
			required.webhooks = append(required.webhooks, command.Receiver)
		case workflowSnapshotAction:
			stream, valid := decodeWorkflowSnapshot(node.Payload)
			if node.ValuePath != "" || !valid {
				return workflowPermissions{}
			}
			required.snapshots = append(required.snapshots, stream)
		case workflowGBPlaybackAction:
			command, valid := decodeWorkflowGBPlayback(node.Payload)
			if node.ValuePath != "" || !valid {
				return workflowPermissions{}
			}
			required.gbPlayback = append(required.gbPlayback, command.grant())
		case workflowMQTTPublishAction:
			command, valid := decodeWorkflowMQTTPublish(node.Payload)
			if node.ValuePath != "" || !valid {
				return workflowPermissions{}
			}
			required.mqttPublish = append(required.mqttPublish, command.Client+"/"+command.Destination)
		default:
			return workflowPermissions{}
		}
	}
	required.fixed = true
	return required
}

func (required workflowPermissions) permits(account *monitorAccount) bool {
	if !required.fixed {
		return false
	}
	for _, grant := range required.variables {
		if !slices.Contains(account.Write, grant) {
			return false
		}
	}
	for _, grant := range required.readVariables {
		if !slices.Contains(account.Read, grant) {
			return false
		}
	}
	for _, grant := range required.scenes {
		if !slices.Contains(account.Scenes, grant) {
			return false
		}
	}
	for _, grant := range required.appearances {
		if !slices.Contains(account.Appearances, grant) {
			return false
		}
	}
	for _, grant := range required.webhooks {
		if !slices.Contains(account.Webhooks, grant) {
			return false
		}
	}
	for _, grant := range required.snapshots {
		if !slices.Contains(account.Snapshots, grant) {
			return false
		}
	}
	for _, grant := range required.mqttPublish {
		if !slices.Contains(account.MQTTPublish, grant) {
			return false
		}
	}
	for _, grant := range required.gbPlayback {
		if !slices.Contains(account.GBPlayback, grant) {
			return false
		}
	}
	for _, source := range required.recordings {
		if !slices.Contains(account.Recordings, source) {
			return false
		}
	}
	return true
}
