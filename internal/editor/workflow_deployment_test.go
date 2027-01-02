//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const workflowDeploymentName = "production.yaml"

func writeWorkflowDeployment(t *testing.T, configPath, body string) string {
	t.Helper()
	dir := configPath + ".workflows"
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, workflowDeploymentName)
	if err := atomicPrivateWrite(path, []byte(body)); err != nil {
		t.Fatal(err)
	}
	return path
}

func workflowDeploymentYAML(id string) string {
	graph := strings.Replace(workflowYAMLExample, "id: monitor", "id: "+id, 1)
	return "schema: streambridge-workflows/v1\ngraphs:\n  - " + strings.ReplaceAll(strings.TrimSpace(graph), "\n", "\n    ") + "\n"
}

func TestWorkflowDeploymentSharesCurrentRevision(t *testing.T) {
	s := testEditor(t)
	path := writeWorkflowDeployment(t, s.path, workflowDeploymentYAML("monitor"))
	if err := ValidateWorkflowSetFile(s.path, workflowDeploymentName); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path + workflowGraphSuffix); !os.IsNotExist(err) {
		t.Fatal("validation created a revision", err)
	}
	if err := s.ConfigureWorkflowSet(workflowDeploymentName, false); err != nil {
		t.Fatal(err)
	}
	check := func(server *Server, revision, imported uint64, id string, paused bool) {
		t.Helper()
		req := workflowRequest(server, http.MethodGet, "")
		req.URL.Path = "/api/workflow/graphs"
		result := httptest.NewRecorder()
		server.ServeHTTP(result, req)
		var response struct {
			Current    workflowGraphRevision
			Deployment workflowDeploymentStatus
		}
		if result.Code != 200 || json.Unmarshal(result.Body.Bytes(), &response) != nil || response.Current.Revision != revision || response.Deployment.ImportedRevision != imported || response.Deployment.File != workflowDeploymentName || strings.Contains(result.Body.String(), "digest") || strings.Contains(result.Body.String(), path) {
			t.Fatalf("unexpected revision response: %s", result.Body)
		}
		graphs := response.Current.Graphs
		if len(graphs) != 1 || graphs[0].ID != id || graphs[0].Paused != paused {
			t.Fatal("unexpected current graph")
		}
	}
	check(s, 1, 1, "monitor", false)
	previous := uint64(1)
	graphCommand(t, s, workflowGraphCommand{Operation: "pause", Revision: &previous, ID: "monitor"}, 200)
	check(s, 2, 1, "monitor", true)
	restarted, err := Listen(s.path, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	if err := restarted.ConfigureWorkflowSet(workflowDeploymentName, false); err != nil {
		t.Fatal(err)
	}
	check(restarted, 2, 1, "monitor", true)
	writeWorkflowDeployment(t, s.path, strings.ReplaceAll(workflowDeploymentYAML("replacement"), "paused: false", ""))
	var observed workflowFileObservation
	if err := restarted.applyWorkflowFileLocked(workflowDeploymentName, &observed); err != nil {
		t.Fatal(err)
	}
	check(restarted, 3, 3, "replacement", true)
	previous = 2
	for _, operation := range []string{"pause", "trigger"} {
		command := workflowGraphCommand{Operation: operation, Revision: &previous, ID: "replacement"}
		if operation == "trigger" {
			command.EventID = "stale-deployment"
		}
		response := graphCommand(t, restarted, command, http.StatusConflict)
		if response.Header().Get("X-Workflow-Reason") != "revision" {
			t.Fatalf("missing revision reason after stale %s", operation)
		}
	}
	previous = 3
	graphCommand(t, restarted, workflowGraphCommand{Operation: "restore", Revision: &previous, RestoreRevision: 2}, 200)
	check(restarted, 4, 3, "monitor", true)
	if err := restarted.applyWorkflowFileLocked(workflowDeploymentName, &observed); err != nil {
		t.Fatal(err)
	}
	check(restarted, 4, 3, "monitor", true)
}

func TestWorkflowDeploymentWatcherRejectsInvalidUpdateAndRecovers(t *testing.T) {
	s := testEditor(t)
	writeWorkflowDeployment(t, s.path, workflowDeploymentYAML("first"))
	if err := s.ConfigureWorkflowSet(workflowDeploymentName, true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); s.workflowWatch(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	current := func() (uint64, bool) {
		s.workflowMu.Lock()
		defer s.workflowMu.Unlock()
		return s.workflowGraphs.Current.Revision, s.workflowDeployment.Rejected
	}
	waitForState := func(revision uint64, rejected bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			rev, blocked := current()
			if rev == revision && blocked == rejected {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("revision %d, rejected %v", rev, blocked)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	onDisk := s.path + workflowGraphSuffix
	before, err := os.ReadFile(onDisk)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkflowDeployment(t, s.path, "schema: streambridge-workflows/v1\ngraphs: invalid\n")
	waitForState(1, true)
	time.Sleep(2100 * time.Millisecond)
	if revision, rejected := current(); revision != 1 || !rejected {
		t.Fatal("repeated invalid file cleared the failure or changed revision")
	}
	if after, err := os.ReadFile(onDisk); err != nil || !bytes.Equal(before, after) {
		t.Fatal("invalid file changed the durable state", err)
	}
	writeWorkflowDeployment(t, s.path, workflowDeploymentYAML("second"))
	waitForState(2, false)
}

func TestWorkflowDeploymentConfigHistoryValidatesBeforeRestore(t *testing.T) {
	for _, endpoint := range []string{"restore", "rollback"} {
		t.Run(endpoint, func(t *testing.T) {
			s := historyEditor(t)
			graph, err := parseWorkflowYAML(workflowYAMLExample)
			if err != nil {
				t.Fatal(err)
			}
			graph.Paused = false
			var emptyRevision uint64
			graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &emptyRevision, Graph: &graph}, http.StatusOK)
			assertRunning := func(event string) {
				t.Helper()
				cfg, ok := s.gateway.ConfigSnapshot()
				if !ok || cfg.WorkflowSetFile != "" {
					t.Fatal("configuration history changed the running deployment")
				}
				revision := uint64(1)
				response := graphCommand(t, s, workflowGraphCommand{
					Operation: "trigger", ID: graph.ID, Revision: &revision, EventID: event,
					Payload: json.RawMessage(`{"sensor":9007199254740993}`),
				}, http.StatusOK)
				if !strings.Contains(response.Body.String(), `"success":true`) {
					t.Fatal("the running workflow no longer executes")
				}
			}
			currentConfig, _ := s.gateway.ConfigSnapshot()
			currentYAML, err := yaml.Marshal(currentConfig)
			if err != nil {
				t.Fatal(err)
			}
			archivedYAML := append([]byte("# Preserve the original workflow deployment declaration.\nworkflow_set_file: "+workflowDeploymentName+"\n"), currentYAML...)
			path := writeWorkflowDeployment(t, s.path, workflowDeploymentYAML("historical"))
			if err := s.save(archivedYAML, "new"); err != nil {
				t.Fatal(err)
			}
			historicalRevision := s.revision(archivedYAML)
			if err := s.save(currentYAML, historicalRevision); err != nil {
				t.Fatal(err)
			}
			input := &document{Revision: s.revision(currentYAML), Restore: historicalRevision}
			assertHistory := func(wantValid bool, wantIssue string) {
				t.Helper()
				var result struct {
					Entries []struct {
						Revision string
						Diff     configPreview
						Issue    string
					}
				}
				if err := json.Unmarshal(api(t, s, "history", nil, http.StatusOK), &result); err != nil {
					t.Fatal(err)
				}
				if len(result.Entries) != 1 || result.Entries[0].Revision != historicalRevision ||
					result.Entries[0].Diff.Valid != wantValid || result.Entries[0].Issue != wantIssue {
					t.Fatalf("unexpected history response: %+v", result)
				}
			}
			assertDisk := func(want []byte) {
				t.Helper()
				if raw, err := os.ReadFile(s.path); err != nil || !bytes.Equal(raw, want) {
					t.Fatal("unexpected gateway YAML", err)
				}
			}
			assertHistory(true, "")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			for _, invalid := range []string{"missing", "malformed"} {
				if invalid == "malformed" {
					writeWorkflowDeployment(t, s.path, "schema: streambridge-workflows/v1\ngraphs: invalid\n")
				}
				assertHistory(false, historyWorkflowDeploymentIssue)
				body := api(t, s, endpoint, input, http.StatusUnprocessableEntity)
				if !strings.Contains(string(body), historyWorkflowDeploymentIssue) || strings.Contains(string(body), path) {
					t.Fatal("restore response did not report the sanitized deployment issue")
				}
				assertDisk(currentYAML)
				assertRunning("after-" + invalid)
			}
			writeWorkflowDeployment(t, s.path, workflowDeploymentYAML("historical"))
			assertHistory(true, "")
			body := api(t, s, endpoint, input, http.StatusOK)
			var result document
			if err := json.Unmarshal(body, &result); err != nil || !result.RestartRequired || result.Revision != historicalRevision {
				t.Fatal("successful restore did not report the new revision and required restart", err)
			}
			assertDisk(archivedYAML)
			if reread := current(t, s); reread.Application != "restart" || !reread.RestartRequired {
				t.Fatal("readback did not report the required restart")
			}
			assertRunning("after-restore")
		})
	}
}

func TestWorkflowDeploymentRejectsUncontrolledFiles(t *testing.T) {
	s := testEditor(t)
	path := writeWorkflowDeployment(t, s.path, workflowDeploymentYAML("valid"))
	invalidNames := []string{"../production.yaml", "/production.yaml", "https://example.invalid/remote.yaml", "nested/file.yaml", "nested\\file.yaml", "productionxyaml", "production.yaml:other"}
	for _, name := range invalidNames {
		if err := ValidateWorkflowSetFile(s.path, name); err == nil {
			t.Errorf("accepted non-local workflow filename %q", name)
		}
	}
	t.Run("permissions", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows directory ACLs are managed by deployment")
		}
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if err := ValidateWorkflowSetFile(s.path, workflowDeploymentName); err == nil {
			t.Fatal("accepted readable workflow file")
		}
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("links", func(t *testing.T) {
		dir := filepath.Dir(path)
		symlink := filepath.Join(dir, "symbolic.yaml")
		if err := os.Symlink(path, symlink); err == nil && ValidateWorkflowSetFile(s.path, filepath.Base(symlink)) == nil {
			t.Fatal("followed symbolic link")
		}
		hardlink := filepath.Join(dir, "hard.yaml")
		if err := os.Link(path, hardlink); err == nil && ValidateWorkflowSetFile(s.path, filepath.Base(hardlink)) == nil {
			t.Fatal("accepted hard link")
		}
	})
	t.Run("asset boundary", func(t *testing.T) {
		t.Setenv("STREAMBRIDGE_ASSETS", filepath.Dir(path))
		if err := ValidateWorkflowSetFile(s.path, workflowDeploymentName); err == nil {
			t.Fatal("accepted deployment in uploaded asset root")
		}
	})
	t.Run("size", func(t *testing.T) {
		writeWorkflowDeployment(t, s.path, strings.Repeat("x", workflowSetYAMLLimit+1))
		if err := ValidateWorkflowSetFile(s.path, workflowDeploymentName); err == nil {
			t.Fatal("accepted oversized deployment")
		}
	})
}

func BenchmarkWorkflowDeploymentUnchangedFile(b *testing.B) {
	configPath := filepath.Join(b.TempDir(), "gateway.yaml")
	directory := configPath + ".workflows"
	if err := os.Mkdir(directory, 0700); err != nil {
		b.Fatal(err)
	}
	data := bytes.Repeat([]byte{'x'}, workflowSetYAMLLimit)
	if err := os.WriteFile(filepath.Join(directory, workflowDeploymentName), data, 0600); err != nil {
		b.Fatal(err)
	}
	_, digest, err := readWorkflowSetFile(configPath, workflowDeploymentName, nil)
	if err != nil {
		b.Fatal(err)
	}
	observed := workflowFileObservation{digest: digest, initialized: true}
	if _, _, err := readWorkflowSetFile(configPath, workflowDeploymentName, &observed); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		current, _, err := readWorkflowSetFile(configPath, workflowDeploymentName, &observed)
		if err != nil || current != nil {
			b.Fatal("unchanged file was read for compilation", err)
		}
	}
}
