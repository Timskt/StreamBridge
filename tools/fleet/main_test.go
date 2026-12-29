package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"streambridge/internal/status"
)

func write(t *testing.T, dir, file, data string) string {
	t.Helper()
	path := filepath.Join(dir, file)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func cli(t *testing.T, path string, want int, flags ...string) string {
	t.Helper()
	var output bytes.Buffer
	if got := run(append([]string{"-config", path}, flags...), &output, &output); got != want {
		t.Fatalf("exit %d, want %d", got, want)
	}
	if strings.Contains(output.String(), "PRIVATE") || strings.Contains(output.String(), "sbw-") {
		t.Fatal("private field in output")
	}
	return output.String()
}

func TestForwardAndHistory(t *testing.T) {
	dir := t.TempDir()
	code := "sbw-" + rand.Text()
	write(t, dir, "node.web-code", code+"\n")
	current := snapshot{
		Snapshot: status.Snapshot{
			Running: true, Sources: []status.Source{
				{ID: "PRIVATE", State: "streaming", LostPackets: 5, Targets: []status.Target{
					{State: "registered", DeviceID: "PRIVATE", Sessions: 2, PendingACKs: 1, ACKTimeouts: 1, VideoGap: 1},
					{State: "scheduled"},
					{State: "disabled"},
				}},
				{State: "idle"},
			},
			Playbacks: []status.Playback{
				{FirstVideoMS: new(int64), SecondVideoMS: new(int64(12)), MaxVideoGapMS: 37},
				{FirstVideoMS: new(int64(100))},
			},
		},
		Resources: &resources{RSSMiB: 22.5, OpenFDs: 30, Goroutines: 55},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/api/status" || r.Host != "127.0.0.1:8080" || r.Header.Get("Origin") != "http://127.0.0.1:8080" || r.Header.Get("Authorization") != "Bearer "+code {
			t.Error("invalid forward headers or path")
		}
		json.NewEncoder(w).Encode(current)
	}))
	defer server.Close()
	monitor := status.NewMonitor(time.Now(), 5, nil)
	monitor.Record(time.Now().Add(-time.Hour), status.Snapshot{})
	monitor.Record(time.Now(), current.Snapshot)
	if err := monitor.WriteHistory(filepath.Join(dir, "latest.json")); err != nil {
		t.Fatal(err)
	}
	path := write(t, dir, "config", fmt.Sprintf(`nodes:
  - name: 一楼
    port: %d
    web_port: 8080
    code_file: node.web-code
  - name: offline
    diagnostics_file: latest.json
`, server.Listener.Addr().(*net.TCPAddr).Port))
	var got report
	if err := json.Unmarshal([]byte(cli(t, path, 0, "-json")), &got); err != nil {
		t.Fatal(err)
	}
	if got.Total != 2 || got.Healthy != 2 || got.Nodes[0].Name != "一楼" || got.Nodes[1].Mode != "file" {
		t.Fatal("wrong summary or order")
	}
	for _, n := range got.Nodes {
		m := n.Metrics
		if m.Sources != 2 || m.Idle != 1 || m.Scheduled != 1 || m.Disabled != 1 || m.Registered != 1 || m.Due != 1 || m.Sessions != 2 || m.VideoGap != 1 || m.PendingACKs != 1 || m.Lost != 5 || m.ACKTimeouts != 1 || m.FirstVideo != 2 || m.SecondVideo != 1 || m.MaxGapMS != 37 {
			t.Fatalf("wrong aggregate %+v", m)
		}
	}
	if got.Nodes[0].Metrics.Resources.RSSMiB != 22.5 || got.Nodes[1].Metrics.Resources != nil {
		t.Fatal("resource presence")
	}
	if got := cli(t, path, 0); !strings.Contains(got, "写出第二帧 1") || !strings.Contains(got, "RSS 22.5 MiB") {
		t.Fatal("text output")
	}
}

func TestNoRedirectAndNodeFailures(t *testing.T) {
	var redirects atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/status" {
			redirects.Add(1)
			return
		}
		switch r.Host {
		case "127.0.0.1:8080":
			http.Redirect(w, r, "/PRIVATE", http.StatusFound)
		case "127.0.0.1:8081":
			http.Error(w, "PRIVATE", http.StatusUnauthorized)
		case "127.0.0.1:8082":
			fmt.Fprint(w, `{"running":true,"alerts":[{"reason":"output_stalled"},{"reason":"PRIVATE"}],"sources":[{"state":"streaming","targets":[{"state":"retrying","video_gap_seconds":7}]}]}`)
		case "127.0.0.1:8083":
			<-r.Context().Done()
		case "127.0.0.1:8084":
			fmt.Fprint(w, `{"running":true,"sources":[{"state":"idle"}]}`)
		}
	}))
	defer server.Close()
	t.Setenv("FLEET_CODE", "sbw-"+rand.Text())
	var config strings.Builder
	config.WriteString("nodes:\n")
	for i := range 5 {
		fmt.Fprintf(&config, " - {name: demo%d, port: %d, web_port: %d, code_env: FLEET_CODE}\n", i, server.Listener.Addr().(*net.TCPAddr).Port, 8080+i)
	}
	got := cli(t, write(t, t.TempDir(), "config", config.String()), 1, "-timeout", "500ms", "-parallel", "2")
	for _, s := range []string{"健康节点 1/5", "http_status", "unauthorized", "gateway_alert", "registration_retry", "output_stalled", "停帧 7s", "unreachable"} {
		if !strings.Contains(got, s) {
			t.Errorf("missing %s", s)
		}
	}
	if redirects.Load() != 0 {
		t.Fatal("redirect followed")
	}
}

func TestBadInventoryAndOldData(t *testing.T) {
	dir := t.TempDir()
	for _, input := range []string{
		"nodes: [{name: test, port: 8888, code: PRIVATE}]",
		"nodes: [{name: test, port: 8888, code_env: TEST, host: PRIVATE}]",
		"nodes: [{name: test, port: 8888, code_env: TEST, code_file: PRIVATE}]",
		"nodes: [{name: t, diagnostics_file: a}, {name: t, diagnostics_file: b}]",
		"nodes: [{name: test, port: 8000, diagnostics_file: a}]",
		"nodes: [{name: test, port: 70000, code_env: TEST}]",
		"nodes: [{name: test, diagnostics_file: PRIVATE}]\n---\nother: a",
	} {
		cli(t, write(t, dir, "config", input), 2)
	}
	path := write(t, dir, "config", "nodes: [{name: demo, diagnostics_file: history}]")
	write(t, dir, "history", `{"format":"streambridge/diagnostics-1","samples":[{"time":"2020-01-01T01:00:00Z","running":true,"sources":[{"state":"idle"}]}]}`)
	if !strings.Contains(cli(t, path, 1), "stale") {
		t.Fatal("old sample marked live")
	}
	for _, invalid := range []string{
		"PRIVATE",
		`{"format":"streambridge/diagnostics-1","samples":[]}`,
		`{"format":"streambridge/diagnostics-1","samples":null}`,
		`{"format":"streambridge/diagnostics-1","samples":[{"running":true}]}`,
	} {
		write(t, dir, "history", invalid)
		if !strings.Contains(cli(t, path, 1), "invalid_diagnostics") {
			t.Fatal("invalid diagnostics accepted")
		}
	}
	if runtime.GOOS != "windows" {
		file := write(t, dir, "node.web-code", "sbw-"+rand.Text())
		if err := os.Chmod(file, 0644); err != nil {
			t.Fatal(err)
		}
		path = write(t, dir, "config", "nodes: [{name: demo, port: 8080, code_file: node.web-code}]")
		if !strings.Contains(cli(t, path, 1), "code_file") {
			t.Fatal("shared code file accepted")
		}
	}
}
