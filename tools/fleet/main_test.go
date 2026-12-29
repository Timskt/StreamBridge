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
	"sync"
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

func TestFixedCodesAndScopedReports(t *testing.T) {
	dir := t.TempDir()
	maintenance, readOnly, observer := "m-$1.!Ab", "read!code-2", "observe!code-3"
	write(t, dir, "fixed.code", maintenance+"\r\n")
	t.Setenv("FLEET_RO", readOnly)
	t.Setenv("FLEET_OBSERVER", observer)
	t.Setenv("FLEET_INVALID", "bad\r\nheader")
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/api/status" {
			t.Error("unexpected status request")
		}
		switch r.Header.Get("Authorization") {
		case "Bearer " + maintenance:
			w.Header().Set(roleHeader, "editor")
		case "Bearer " + readOnly:
			w.Header().Set(roleHeader, "read_only")
		case "Bearer " + observer:
			w.Header().Set(roleHeader, "observer")
			if r.Host == "127.0.0.1:8081" {
				fmt.Fprint(w, `{"running":true,"streams":[{"id":"PRIVATE","state":"PRIVATE"}]}`)
				return
			}
			fmt.Fprint(w, `{"running":true,"streams":[{"id":"PRIVATE","state":"streaming","fps":25},{"state":"idle"},{"state":"disabled"}],"resources":{"rss_mib":99},"sources":[{"id":"PRIVATE"}]}`)
			return
		default:
			t.Error("unexpected authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"running":true,"sources":[{"id":"PRIVATE","state":"streaming","targets":[{"state":"registered"}]}]}`)
	}))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	path := write(t, dir, "config", fmt.Sprintf(`nodes:
 - {name: maint, port: %d, role: editor, code_file: fixed.code}
 - {name: readonly, port: %d, role: read_only, code_env: FLEET_RO}
 - {name: scoped, port: %d, role: observer, code_env: FLEET_OBSERVER}
 - {name: gap, port: %d, web_port: 8081, code_env: FLEET_OBSERVER}
 - {name: auth_mismatch, port: %d, role: observer, code_file: fixed.code}
 - {name: invalid, port: %d, code_env: FLEET_INVALID}
`, port, port, port, port, port, port))
	out := cli(t, path, 1, "-json")
	var got report
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.ObservedAt.IsZero() || got.Healthy != 3 || requests.Load() != 5 {
		t.Fatalf("unexpected report summary: %v, requests=%d", err, requests.Load())
	}
	if got.Nodes[0].Role != "editor" || got.Nodes[1].Role != "read_only" || got.Nodes[1].Scope != "gateway" || got.Nodes[1].Metrics.Registered != 1 {
		t.Fatal("missing gateway metrics or role")
	}
	scoped := got.Nodes[2]
	if scoped.Role != "observer" || scoped.Scope != "authorized_streams" || scoped.Metrics != nil || *scoped.Streams != (streamMetrics{Total: 3, Streaming: 1, Idle: 1, Disabled: 1}) {
		t.Fatal("observer scope was expanded or counted incorrectly")
	}
	for i, want := range []string{"stream_unavailable", "role_mismatch", "invalid_code"} {
		entry := got.Nodes[3+i]
		if entry.Healthy || len(entry.Issues) != 1 || entry.Issues[0] != want {
			t.Errorf("node %d should report %s", 3+i, want)
		}
	}
	for _, code := range []string{maintenance, readOnly, observer} {
		if strings.Contains(out, code) {
			t.Fatal("credential in report")
		}
	}
}

func TestReporterBoundsAndProxyIsolation(t *testing.T) {
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	t.Setenv("HTTP_PROXY", proxy.URL)
	t.Setenv("NO_PROXY", "")
	t.Setenv("FLEET_BOUND", "fb!local-1")
	dir := t.TempDir()
	const maxNodes = 64
	const maxWorkers = 32
	var active, peak atomic.Int32
	barrier := make(chan struct{})
	var complete sync.Once
	const valid = `{"running":true,"sources":[{"state":"idle"}]}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host == "127.0.0.1:8098" {
			fmt.Fprint(w, valid, strings.Repeat(" ", (4<<20)-len(valid)))
			return
		}
		if r.Host == "127.0.0.1:8099" {
			fmt.Fprint(w, valid, strings.Repeat(" ", (4<<20)-len(valid)+1))
			return
		}
		n := active.Add(1)
		defer active.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		if n == maxWorkers {
			complete.Do(func() { close(barrier) })
		}
		select {
		case <-barrier:
			fmt.Fprint(w, valid)
		case <-r.Context().Done():
		}
	}))
	defer server.Close()
	port := server.Listener.Addr().(*net.TCPAddr).Port
	var cfg strings.Builder
	cfg.WriteString("nodes:\n")
	for i := range maxNodes {
		fmt.Fprintf(&cfg, " - {name: n%d, port: %d, code_env: FLEET_BOUND}\n", i, port)
	}
	fmt.Fprintf(&cfg, " - {name: at_max, port: %d, web_port: 8098, code_env: FLEET_BOUND}\n", port)
	fmt.Fprintf(&cfg, " - {name: above_max, port: %d, web_port: 8099, code_env: FLEET_BOUND}\n", port)
	path := write(t, dir, "inventory", cfg.String()+strings.Repeat(" ", (1<<20)-cfg.Len()))
	var report report
	if err := json.Unmarshal([]byte(cli(t, path, 1, "-parallel", "32", "-timeout", "8s", "-json")), &report); err != nil {
		t.Fatal(err)
	}
	if peak.Load() != maxWorkers || hits.Load() != 0 || report.Healthy != maxNodes+1 || report.Total != maxNodes+2 || report.Nodes[maxNodes+1].Issues[0] != "invalid_status" {
		t.Fatal("worker, transport or response bound changed")
	}
	for i := range maxNodes {
		if report.Nodes[i].Name != fmt.Sprintf("n%d", i) {
			t.Fatal("report reordered simultaneous nodes")
		}
	}
	if !strings.Contains(cli(t, write(t, dir, "oversize", cfg.String()+strings.Repeat(" ", (1<<20)-cfg.Len()+1)), 2), "无法读取节点清单") {
		t.Fatal("oversized inventory accepted")
	}
	const diagnostic = `{"format":"streambridge/diagnostics-1","samples":[{"time":%q,"running":true,"sources":[{"state":"idle"}]}]}`
	data := fmt.Sprintf(diagnostic, time.Now().Format(time.RFC3339Nano))
	file := write(t, dir, "diagnostics", data+strings.Repeat(" ", (32<<20)-len(data)))
	path = write(t, dir, "offline", "nodes: [{name: n, diagnostics_file: diagnostics}]")
	cli(t, path, 0, "-json")
	if err := os.Truncate(file, (32<<20)+1); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cli(t, path, 1), "invalid_diagnostics") {
		t.Fatal("oversized diagnostic file accepted")
	}
}
