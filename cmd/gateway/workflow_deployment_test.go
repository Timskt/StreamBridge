package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"streambridge/internal/app"
)

func TestWorkflowDeploymentCLI(t *testing.T) {
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	path := filepath.Join(t.TempDir(), "gateway.yaml")
	const valid = "rtsp_listen: 127.0.0.1:8554\nsources: [{id: local, url: 'rtsp://127.0.0.1:1/idle', on_demand: true, rtsp_outputs: [{path: /inline, username: sample-user, password: simulated-local-value}]}]\nworkflow_set: {schema: streambridge-workflows/v1, graphs: []}\n"
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(valid)
	err := run([]string{"validate", "--config", path})
	if app.Lite && (err == nil || !strings.Contains(err.Error(), "standard")) || !app.Lite && err != nil {
		t.Fatalf("validation during %s: %v", app.Edition, err)
	}
	if err := run([]string{"run", "--config", path}); err == nil || !strings.Contains(err.Error(), "run --web") {
		t.Fatalf("run without a workbench returned: %v", err)
	}
	if !app.Lite {
		write(strings.Replace(valid, "graphs: []", "graphs: [{id: incomplete}]", 1))
		if err := run([]string{"validate", "--config", path}); err == nil {
			t.Fatal("CLI validation accepted a malformed workflow")
		}
	}
	if _, err := os.Stat(path + ".streambridge-workflows.json"); !os.IsNotExist(err) {
		t.Fatal("CLI validation created workflow state", err)
	}
}
