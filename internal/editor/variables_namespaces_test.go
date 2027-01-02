//go:build !lite && !liteweb

package editor

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"streambridge/internal/automation"
	"streambridge/internal/config"
	"streambridge/internal/mqttclient"
)

const customNamespace = "user.line1"

func namespaceEditor(t *testing.T) *Server {
	t.Helper()
	s := testEditor(t)
	initial := namespaceDocument(t, s)
	initial.Config.VariableNamespaces = config.VariableScopes{customNamespace}
	api(t, s, "save", &initial, http.StatusOK)
	if err := s.ConfigureVariableNamespaces(nil); err != nil {
		t.Fatal(err)
	}
	return s
}

func namespaceConfigurationWithout(t *testing.T, s *Server) *document {
	t.Helper()
	candidate := current(t, s)
	candidate.Config.VariableNamespaces = config.VariableScopes{}
	return &candidate
}

func TestVariableNamespaceRevocation(t *testing.T) {
	s := namespaceEditor(t)
	change := namespaceConfigurationWithout(t, s)
	var revision uint64
	graph := workflowScheduleExample()
	graph.Nodes[0].Payload = json.RawMessage(`{"namespace":"user.line1","key":"reading","type":"string","ttl_seconds":60}`)
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, 200)
	api(t, s, "preview", change, http.StatusUnprocessableEntity)
	api(t, s, "save", change, http.StatusUnprocessableEntity)
	revision++
	graphCommand(t, s, workflowGraphCommand{Operation: "delete", Revision: &revision, ID: graph.ID}, 200)

	withFilter := current(t, s)
	withFilter.Config.Filters = []config.Filter{{ID: "overlay", Layers: []config.FilterLayer{{
		Type: "text", File: "fixture.json", Data: &config.OverlayData{Field: "value", Variable: customNamespace + ":reading"},
	}}}}
	api(t, s, "save", &withFilter, http.StatusOK)
	change = namespaceConfigurationWithout(t, s)
	api(t, s, "save", change, http.StatusBadRequest)
	change.Config.Filters = nil

	const path = "/api/variables?namespace=user.line1&key=reading"
	command := `{"operation":"set","namespace":"user.line1","key":"reading","type":"number","value":7,"ttl_seconds":60}`
	post := func(body string) int {
		return variableResponse(t, s, http.MethodPost, "/api/variables", body).Code
	}
	if post(command) != http.StatusOK {
		t.Fatal("declared namespace did not accept writes")
	}
	api(t, s, "save", change, http.StatusUnprocessableEntity)
	if post(`{"operation":"delete","namespace":"user.line1","key":"reading"}`) != http.StatusOK {
		t.Fatal("could not delete active value")
	}
	api(t, s, "save", change, http.StatusOK)
	if s.availableScopes().Includes(customNamespace) || post(command) != http.StatusForbidden || variableResponse(t, s, http.MethodGet, path, "").Code != http.StatusForbidden {
		t.Fatal("saved removal did not revoke admission")
	}
	// A delayed writer holding the old store still goes through the same admission gate.
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	result := s.writeVariable(t.Context(), store, automation.VariableMutation{Operation: automation.VariableChangeIncrement,
		Principal: variableWorkflow, Namespace: customNamespace, Key: "reading", Delta: 1, TTL: time.Minute})
	if !errors.Is(result.Err, automation.ErrVariablePermission) {
		t.Fatal("queued writer bypassed revocation", result.Err)
	}
	revision++
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, http.StatusUnprocessableEntity)
	readded := current(t, s)
	readded.Config.VariableNamespaces = config.VariableScopes{customNamespace}
	api(t, s, "save", &readded, http.StatusOK)
	const list = "/api/variables?view=namespaces"
	if response := variableResponse(t, s, http.MethodGet, list, ""); response.Code != http.StatusOK || strings.Contains(response.Body.String(), customNamespace) || post(command) != http.StatusForbidden {
		t.Fatal("adding a revoked scope before restart widened admission")
	}
}

func TestVariableNamespaceIntegrationAndMQTT(t *testing.T) {
	s := namespaceEditor(t)
	var revision uint64
	graph := workflowScheduleExample()
	graph.Nodes[0].Payload = json.RawMessage(`{"namespace":"user.line1","key":"reading","type":"string","ttl_seconds":60}`)
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, 200)
	allowed := monitorAccount{ID: "relay", Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Read: []string{customNamespace + ":reading"}, Write: []string{customNamespace + ":reading"}}
	configure := func(account monitorAccount) error {
		data, err := json.Marshal([]monitorAccount{account})
		if err != nil {
			t.Fatal(err)
		}
		return s.ConfigureAccounts(string(data))
	}
	for _, grant := range []string{"user.other:reading", customNamespace + ":*"} {
		invalid := allowed
		invalid.Write = []string{grant}
		if err := configure(invalid); err == nil {
			t.Fatal("accepted undeclared or wildcard grant", grant)
		}
	}
	if err := configure(allowed); err != nil {
		t.Fatal(err)
	}
	message := mqttclient.WorkflowMessage{GraphID: graph.ID, ID: "reading", Payload: []byte(`{"trigger":"sample"}`)}
	if err := s.mqttWorkflowInput(t.Context(), message); !errors.Is(err, automation.ErrWorkflowNode) {
		t.Fatal("MQTT without a mapped account wrote to a custom scope", err)
	}
	message.AccountID = allowed.ID
	if err := s.mqttWorkflowInput(t.Context(), message); err != nil {
		t.Fatal(err)
	}
	for _, target := range []struct {
		key    string
		status int
	}{{"reading", http.StatusOK}, {"neighbor", http.StatusForbidden}} {
		request := variableRequest(s, http.MethodGet, "/api/variables?namespace=user.line1&key="+target.key, "")
		request.Header.Set("Authorization", "Bearer "+allowed.Code)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, request)
		if response.Code != target.status || target.status == http.StatusOK && !strings.Contains(response.Body.String(), `"sample"`) {
			t.Fatal("unexpected variable grant decision", target.key, response.Code)
		}
	}
	revision++
	graphCommand(t, s, workflowGraphCommand{Operation: "delete", Revision: &revision, ID: graph.ID}, 200)
	if response := variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"delete","namespace":"user.line1","key":"reading"}`); response.Code != http.StatusOK {
		t.Fatal("could not clear MQTT sample")
	}
	api(t, s, "save", namespaceConfigurationWithout(t, s), http.StatusUnprocessableEntity)
}

func TestVariableNamespaceWorkflowFile(t *testing.T) {
	s := namespaceEditor(t)
	definition := strings.Replace(workflowDeploymentYAML("monitor"), "key: readout", "namespace: user.line1\n          key: readout", 1)
	writeWorkflowDeployment(t, s.path, definition)
	cfg := config.Config{WorkflowSetFile: workflowDeploymentName}
	if err := ValidateWorkflowDeployment(s.path, &cfg); err == nil {
		t.Fatal("undeclared scope bypassed file validation")
	}
	cfg.VariableNamespaces = config.VariableScopes{customNamespace}
	if err := ValidateWorkflowDeployment(s.path, &cfg); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureWorkflowDeployment(&cfg, false); err != nil {
		t.Fatal(err)
	}
	api(t, s, "save", namespaceConfigurationWithout(t, s), http.StatusUnprocessableEntity)
}

func TestVariableNamespaceDeploymentAfterGraphEdit(t *testing.T) {
	for _, kind := range []string{"inline", "file"} {
		t.Run(kind, func(t *testing.T) {
			s := testEditor(t)
			definition := strings.Replace(workflowDeploymentYAML("monitor"), "key: readout", "namespace: user.line1\n          key: readout", 1)
			source := string(inlineWorkflowConfig(definition))
			if kind == "file" {
				writeWorkflowDeployment(t, s.path, definition)
				source = inlineWorkflowGateway + "workflow_set_file: " + workflowDeploymentName + "\n"
			}
			source = strings.Replace(source, "rtsp://127.0.0.1:1/idle", "${CAMERA_URL}", 1)
			raw := []byte("variable_namespaces: [user.line1]\n" + source)
			if err := os.WriteFile(s.path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := parseImportedTemplate(raw)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.ConfigureVariableNamespaces(&cfg); err != nil {
				t.Fatal(err)
			}
			if err := s.ConfigureWorkflowDeployment(&cfg, false); err != nil {
				t.Fatal(err)
			}
			// A Web edit preserves the deployment marker. Its original YAML still
			// needs user.line1 even after its graph leaves the active revision.
			revision := uint64(1)
			graphCommand(t, s, workflowGraphCommand{Operation: "delete", ID: "monitor", Revision: &revision}, http.StatusOK)
			if err := ValidateWorkflowDeployment(s.path, &cfg); err != nil {
				t.Fatal(err)
			}
			cfg.VariableNamespaces = nil
			if err := ValidateWorkflowDeployment(s.path, &cfg); err == nil {
				t.Error("startup accepted a deployment with an undeclared namespace")
			}
			change := namespaceConfigurationWithout(t, s)
			for _, action := range []string{"validate", "preview", "save"} {
				api(t, s, action, change, http.StatusUnprocessableEntity)
			}
			for _, query := range []string{"", "?mode=save"} {
				assertTemplateImport(t, s, templateImportRequest(s, query, change.Revision, []byte(source)), http.StatusUnprocessableEntity)
			}
			state, _ := readInlineWorkflowState(t, s)
			if state.Revision != 2 || len(state.Graphs) != 0 || current(t, s).Revision != change.Revision {
				t.Fatal("validation modified a saved revision")
			}
			// Evict the imported revision as the bounded history would after
			// additional edits. Rechecking the source must still preserve our edit.
			evicted := *s.workflowGraphs
			evicted.History = nil
			restarted := &Server{path: s.path, workflowGraphs: &evicted}
			if err := restarted.ConfigureWorkflowDeployment(&cfg, false); err == nil {
				t.Fatal("evicted deployment bypassed namespace validation")
			}
			cfg.VariableNamespaces = config.VariableScopes{customNamespace}
			if err := restarted.ConfigureVariableNamespaces(&cfg); err != nil {
				t.Fatal(err)
			}
			if err := restarted.ConfigureWorkflowDeployment(&cfg, false); err != nil || restarted.workflowGraphs.Current.Revision != 2 {
				t.Fatal("rechecking the deployment replaced a newer edit", err)
			}
		})
	}
}

func TestVariableNamespaceRevocationDuringPersistentBatch(t *testing.T) {
	s := testEditor(t)
	initial := namespaceDocument(t, s)
	initial.Config.VariableNamespaces = config.VariableScopes{customNamespace, "user.line10"}
	api(t, s, "save", &initial, http.StatusOK)
	if err := s.ConfigureVariableNamespaces(nil); err != nil {
		t.Fatal(err)
	}
	store, err := s.variableStoreForEditor()
	if err != nil {
		t.Fatal(err)
	}
	// Queue writes while the removal is flushing the old namespace's snapshot.
	flushing, resume := make(chan struct{}), make(chan struct{})
	var saved automation.VariableSnapshot
	if err := store.EnablePersistence(variablePrincipal, saved, func(next automation.VariableSnapshot) error {
		if next.Revision == 0 {
			close(flushing)
			select {
			case <-resume:
			case <-t.Context().Done():
				return t.Context().Err()
			}
		}
		saved = next
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s.variablePersist = true
	s.variableWrites = new(variableWriteQueue)
	change := current(t, s)
	change.Config.VariableNamespaces = config.VariableScopes{"user.line10"}
	body, err := json.Marshal(change)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/save", body))
		done <- w.Code
	}()
	select {
	case <-flushing:
	case status := <-done:
		t.Fatal("removal did not flush pending state", status)
	}
	var writes []chan variableWriteResult
	for i, name := range []string{customNamespace, "user.line10", "web"} {
		result := make(chan variableWriteResult, 1)
		writes = append(writes, result)
		go func() {
			result <- s.writeVariable(t.Context(), store, automation.VariableMutation{Operation: automation.VariableChangeIncrement,
				Principal: variablePrincipal, Namespace: name, Key: "count", Delta: int64(i + 1), TTL: time.Hour})
		}()
		waitForVariableWrites(t, s, i+1)
	}
	close(resume)
	if status := <-done; status != http.StatusOK {
		t.Fatal("namespace removal failed", status)
	}
	if result := <-writes[0]; !errors.Is(result.Err, automation.ErrVariablePermission) || result.Applied {
		t.Fatal("pending write to removed scope was accepted")
	}
	for _, result := range writes[1:] {
		if !(<-result).Applied {
			t.Fatal("removal also rejected a valid write")
		}
	}
	if len(saved.Values) != 2 || saved.Revision != 2 || saved.Values[0].Namespace != "user.line10" || string(saved.Values[0].JSON) != "2" ||
		saved.Values[1].Namespace != "web" || string(saved.Values[1].JSON) != "3" {
		t.Fatal("batch mixed same-name keys from different namespaces")
	}
}

func TestVariableNamespaceImportHistoryAndObservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := namespaceEditor(t)
		change := namespaceConfigurationWithout(t, s)
		removedYAML := api(t, s, "export", change, http.StatusOK)
		const path = "/api/variables?view=changes&namespace=user.line1"
		post := func(body string) {
			t.Helper()
			if response := variableResponse(t, s, http.MethodPost, "/api/variables", body); response.Code != http.StatusOK {
				t.Fatal("failed to update fixture", response.Code)
			}
		}
		post(`{"operation":"set","namespace":"user.line1","key":"temp","type":"number","value":1,"ttl_seconds":60}`)
		for _, query := range []string{"", "?mode=save"} {
			assertTemplateImport(t, s, templateImportRequest(s, query, change.Revision, removedYAML), http.StatusUnprocessableEntity)
		}
		post(`{"operation":"delete","namespace":"user.line1","key":"temp"}`)
		var feed struct{ Epoch, Cursor string }
		if err := json.Unmarshal(variableResponse(t, s, http.MethodGet, path, "").Body.Bytes(), &feed); err != nil || feed.Cursor != "2" {
			t.Fatal("expected two events", err)
		}
		start := time.Now()
		wait := path + "&epoch=" + feed.Epoch + "&after=" + feed.Cursor + "&wait=1"
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- variableResponse(t, s, http.MethodGet, wait, "") }()
		synctest.Wait()
		if len(variableObservationSlots) == 0 {
			t.Fatal("observer did not enter the wait")
		}
		assertTemplateImport(t, s, templateImportRequest(s, "?mode=save", change.Revision, removedYAML), http.StatusOK)
		if result := <-done; result.Code != http.StatusForbidden || time.Since(start) > time.Second || len(variableObservationSlots) != 0 {
			t.Fatal("revocation did not release pending observer", result.Code)
		}
		api(t, s, "restore", &document{Revision: current(t, s).Revision, Restore: change.Revision}, http.StatusOK)
		if !current(t, s).Config.VariableNamespaces.Includes(customNamespace) || variableResponse(t, s, http.MethodGet, path, "").Code != http.StatusForbidden {
			t.Fatal("restored declaration must await restart")
		}
	})
}

func TestVariableNamespaceHysteresis(t *testing.T) {
	s := namespaceEditor(t)
	step := &automation.WorkflowHysteresis{Namespace: "user.unknown", Key: "heat", Path: "/t", High: json.RawMessage("30"), Low: json.RawMessage("27"), TTLSeconds: 60}
	graph := workflowGraphDefinition{ID: "temp", Entry: "check", ReplayTTLSeconds: 60, Nodes: []automation.GraphNode{{ID: "check", Hysteresis: step}}}
	sim := workflowGraphCommand{Operation: "simulate", Graph: &graph, Payload: json.RawMessage(`{"t":32}`)}
	graphCommand(t, s, sim, http.StatusUnprocessableEntity)
	step.Namespace = customNamespace
	graphCommand(t, s, sim, http.StatusOK)
	var revision uint64
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: &graph}, http.StatusOK)
	api(t, s, "save", namespaceConfigurationWithout(t, s), http.StatusUnprocessableEntity)
	account := monitorAccount{ID: "relay", Role: "integration", Code: rand.Text(), Workflows: []string{graph.ID}, Read: []string{customNamespace + ":heat"}, Write: []string{customNamespace + ":heat"}}
	writeOnly := account
	writeOnly.ID, writeOnly.Code, writeOnly.Read = "write-only", rand.Text(), nil
	data, err := json.Marshal([]monitorAccount{account, writeOnly})
	if err != nil || s.ConfigureAccounts(string(data)) != nil {
		t.Fatal("configure service identities")
	}
	input := mqttclient.WorkflowMessage{GraphID: graph.ID, ID: "hot", AccountID: writeOnly.ID, Payload: sim.Payload}
	if err := s.mqttWorkflowInput(t.Context(), input); !errors.Is(err, automation.ErrWorkflowNode) {
		t.Fatal("hysteresis needs both read and write grants", err)
	}
	const path = "/api/variables?namespace=user.line1&key=heat"
	if variableResponse(t, s, http.MethodGet, path, "").Code != http.StatusNotFound {
		t.Fatal("simulation or rejected client wrote live state")
	}
	input.AccountID = account.ID
	if err := s.mqttWorkflowInput(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	value := variableResponse(t, s, http.MethodGet, path, "").Body.String()
	if !strings.Contains(value, `"value":true`) {
		t.Fatal("authorized client did not write state")
	}
	revision++
	replay := workflowGraphCommand{Operation: "replay", ID: graph.ID, Revision: &revision, EventID: "hot"}
	if body := graphCommand(t, s, replay, http.StatusOK).Body.String(); !strings.Contains(body, `"side_effects":false`) || variableResponse(t, s, http.MethodGet, path, "").Body.String() != value {
		t.Fatal("replay changed live state")
	}
}

func TestVariableNamespaceSnapshotCompatibility(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := namespaceEditor(t)
		policy := config.Config{VariablePersistence: new(true)}
		open := func() *Server {
			t.Helper()
			next, err := Listen(s.path, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { next.Close() })
			return next
		}
		storeOf := func(which *Server) *automation.Variables {
			t.Helper()
			store, err := which.variableStoreForEditor()
			if err != nil {
				t.Fatal(err)
			}
			return store
		}
		startup := func() (*Server, func()) {
			t.Helper()
			current := open()
			if err := current.ConfigureVariableNamespaces(nil); err != nil {
				t.Fatal(err)
			}
			return current, startVariableStore(t, current, policy)
		}
		check := func(store *automation.Variables, namespace, key, want string) {
			t.Helper()
			value, found, err := store.Get(variablePrincipal, namespace, key)
			if err != nil || !found || string(value.JSON) != want {
				t.Fatalf("could not restore %s:%s: found=%v err=%v", namespace, key, found, err)
			}
		}
		legacy := open()
		closeLegacy := startVariableStore(t, legacy, policy)
		if _, err := storeOf(legacy).Increment(variablePrincipal, "web", "legacy", 9007199254740993, time.Hour); err != nil {
			t.Fatal(err)
		}
		closeLegacy()
		api(t, s, "save", namespaceConfigurationWithout(t, s), http.StatusUnprocessableEntity) // standalone cannot synchronize a disk store
		first, closeFirst := startup()
		store := storeOf(first)
		check(store, "web", "legacy", "9007199254740993")
		if err := store.SetHistoryPersistence(variablePrincipal, customNamespace, true); err != nil {
			t.Fatal(err)
		}
		api(t, first, "save", namespaceConfigurationWithout(t, first), http.StatusUnprocessableEntity)
		if _, err := store.Increment(variablePrincipal, customNamespace, "sample", 17, time.Hour); err != nil {
			t.Fatal(err)
		}
		closeFirst()
		second, closeSecond := startup()
		store = storeOf(second)
		check(store, customNamespace, "sample", "17")
		history, err := store.History(variablePrincipal, customNamespace, 0)
		if err != nil || len(history) != 1 || history[0].Key != "sample" {
			t.Fatal("failed to restore namespace history", err)
		}
		if err := store.SetHistoryPersistence(variablePrincipal, customNamespace, false); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Delete(variablePrincipal, customNamespace, "sample"); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Increment(variablePrincipal, customNamespace, "expires", 1, time.Second); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		api(t, second, "save", namespaceConfigurationWithout(t, second), http.StatusOK)
		closeSecond()
		third, closeThird := startup()
		defer closeThird()
		check(storeOf(third), "web", "legacy", "9007199254740993")
		if _, err := os.Stat(config.VariableSnapshotPaths(s.path)[0]); err != nil || third.availableScopes().Includes(customNamespace) {
			t.Fatal("restart after removing an expired namespace failed", err)
		}
	})
}
