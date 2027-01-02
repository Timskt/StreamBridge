package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWatchPreservesPlaybackStatesAndCauses(t *testing.T) {
	for _, tc := range []struct{ stage, reason string }{
		{"sdp", ""}, {"waiting_keyframe", ""}, {"rejected", "oversized"}, {"rejected", "identity"},
		{"closed", "playback_paused"}, {"closed", "target_disabled"}, {"closed", "reload_media_capacity"},
		{"closed", "reload_channel_removed"}, {"closed", "reload_viewer_changed"},
	} {
		data := fmt.Sprintf(`{"format":"streambridge/diagnostics-1","playbacks":[{"stage":%q,"reason":%q},{"stage":"custom","reason":"custom"}]}`, tc.stage, tc.reason)
		got, issue := decodeWatchIncident([]byte(data))
		if issue != "" || len(got.Playbacks) != 2 {
			t.Fatalf("invalid diagnostics: %s", issue)
		}
		if call := got.Playbacks[0]; call.Stage != tc.stage || call.Reason != tc.reason {
			t.Errorf("%s/%s was projected as %s/%s", tc.stage, tc.reason, call.Stage, call.Reason)
		}
		if call := got.Playbacks[1]; call.Stage != "other" || call.Reason != "other" {
			t.Fatal("nonstandard playback labels leaked from the remote response")
		}
	}
}

func TestWatchRecordsGapsAndResumesWithProjectedEvidence(t *testing.T) {
	const code = "PRIVATE-synthetic-watch-code"
	const fixture = `{"running":true,"uptime_seconds":20,"sources":[{"id":"PRIVATE-camera","state":"streaming","video_frames":123,"targets":[{"id":"PRIVATE-target","device_id":"PRIVATE-device","state":"registered","video_frames":50}]}],"resources":{"rss_mib":26,"private_mib":60,"network_endpoints":0,"handles":251,"secret":"PRIVATE-resource"},"preview_decoders":{"active":1,"rss_mib":77},"processing":[{"source":"PRIVATE-camera","pid":987654,"rss_mib":30}],"unknown":"PRIVATE-field"}`
	const incident = `{"format":"streambridge/diagnostics-1","samples":[{"time":"2026-01-01T12:00:00Z","running":true,"sources":[{"id":"PRIVATE-camera","state":"streaming","video_frames":100}]}],"playbacks":[{"id":1,"source":"source-1","target":"PRIVATE-target","stage":"waiting_ack","reason":"PRIVATE-cause","external_decode":"PRIVATE-field","max_video_gap_ms":51,"tcp_failure":{"frame_bytes":100,"written_bytes":10}}]}`
	dir := t.TempDir()
	codePath := write(t, dir, "code", code+"\r\n")
	output := filepath.Join(dir, "evidence.ndjson")
	file, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer "+code || r.Host != "127.0.0.1:18080" || r.Header.Get("Origin") != "http://127.0.0.1:18080" {
			t.Error("invalid watch request headers")
		}
		w.Header().Set(roleHeader, "read_only")
		if r.URL.Path == "/api/diagnostics" {
			fmt.Fprint(w, incident)
			return
		}
		if r.URL.Path != "/api/status" {
			t.Error("unexpected watch endpoint")
		}
		switch requests.Add(1) {
		case 2:
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
			return
		case 3:
			written, err := os.ReadFile(output)
			if err != nil || !bytes.Contains(written, []byte(`"issue":"unreachable"`)) {
				t.Error("previous samples were not persisted before the next request")
			}
		}
		fmt.Fprint(w, fixture)
	}))
	defer server.Close()
	_, portString, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(portString, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	n := node{Port: uint16(port), WebPort: 18080, Role: "read_only", CodeFile: codePath}
	// Keep the capture window comfortably longer than the per-request timeout.
	// Under a parallel full-suite load, a 450 ms window could expire while the
	// first local HTTP request was still being scheduled, making the intended
	// gap-and-recovery assertions nondeterministic.
	result, err := watchNode(t.Context(), n, fleetClient(500*time.Millisecond), file, 50*time.Millisecond, 2*time.Second)
	if err != nil || result.Samples < 3 || result.Gaps != 1 || result.Issue != "" {
		t.Fatalf("watch result %+v, error=%v", result, err)
	}
	written, err := os.ReadFile(output)
	if err != nil || strings.Contains(string(written), "PRIVATE") || strings.Contains(string(written), "987654") {
		t.Fatal("watch file missing or contains a private field")
	}
	lines := bytes.Split(bytes.TrimSpace(written), []byte{10})
	if len(lines) != result.Samples+result.Gaps+1 {
		t.Fatal("watch evidence row count differs from summary")
	}
	var first, gap, recovered, last watchEntry
	for i, destination := range map[int]*watchEntry{0: &first, 1: &gap, 2: &recovered, len(lines) - 1: &last} {
		if err := json.Unmarshal(lines[i], destination); err != nil {
			t.Fatal(err)
		}
	}
	if first.Sample == nil || first.Sample.Gateway.InputFrames != 123 || first.Sample.Gateway.GBWrittenFrames != 50 || first.Sample.Resources.Endpoints == nil || *first.Sample.Resources.Endpoints != 0 || first.Sample.Processing.Active != 1 || first.Sample.Preview.Active != 1 {
		t.Fatal("watch lost resource or pipeline counters")
	}
	if gap.Type != "gap" || gap.Issue != "unreachable" || gap.Sample != nil || recovered.Type != "sample" || recovered.ElapsedMS < gap.ElapsedMS {
		t.Fatal("watch gap replaced counters or prevented recovery")
	}
	if last.Diagnostics == nil || len(last.Diagnostics.Recent) != 1 || len(last.Diagnostics.Playbacks) != 1 {
		t.Fatal("final diagnostic projection missing")
	}
	if p := last.Diagnostics.Playbacks[0]; p.Source != "source-1" || p.Target != "" || p.Stage != "waiting_ack" || p.Reason != "other" || p.ExternalDecode != "unknown" || p.TCPFailure.WrittenBytes != 10 {
		t.Fatal("playback projection discarded supported evidence or included unknown details")
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(output); err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("watch evidence permissions: %v", err)
		}
	}
}

func TestWatchRejectsOverwriteAndUnauthorizedScope(t *testing.T) {
	dir := t.TempDir()
	for _, role := range []string{"observer", "read_only"} {
		path := write(t, dir, "config", fmt.Sprintf("nodes:\n  - name: node\n    port: 18080\n    role: %s\n    code_file: code\n", role))
		output := filepath.Join(dir, "evidence")
		if role == "read_only" {
			write(t, dir, "evidence", "keep")
		}
		var result bytes.Buffer
		if code := run([]string{"watch", "-config", path, "-output", output}, &result, &result); code != 2 {
			t.Fatalf("scope or overwrite returned %d, want 2", code)
		}
		if data, err := os.ReadFile(output); role == "read_only" && (err != nil || string(data) != "keep") || role == "observer" && !os.IsNotExist(err) {
			t.Fatal("refused capture changed the evidence path")
		}
	}
}
