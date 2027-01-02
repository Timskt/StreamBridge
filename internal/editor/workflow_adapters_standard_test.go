//go:build !lite && !liteweb

package editor

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestWorkflowAdapterContract(t *testing.T) {
	const now = 1234567890
	fixture := adapterFixture(now)
	for _, pair := range [][2]string{
		{"\"schema\":1,", ""}, {"\"schema\":1", "\"schema\":2"}, {"\"peak\":1", "\"peak\":2"},
		{`"inflight":0`, `"inflight":1.0`}, {`"inflight":0,"peak":1`, `"inflight":1,"peak":0`},
		{`"pending":12`, `"pending":12,"pend\u0069ng":12`}, {`"adapter":`, `"adapter":"relay","adapter":`},
		{`"last_result":`, `"LAST_RESULT":`}, {`"pending":12`, `"bad":12`},
		{`"last_error":""`, `"last_error":"user input"`}, {`"last_error":""`, `"last_error":null`},
		{`"last_error":""`, `"last_error":"","extra":1`}, {`"ready"`, `"not-ready"`},
		{`"started_ms":1`, `"started_ms":false`}, {`"updated_ms":1234567890`, `"updated_ms":-123`},
		{`"received":9223372036854775807`, `"received":9223372036854775808`},
		{`"unconfirmed":2`, `"unconfirmed":{}`}, {`"unconfirmed":2`, `"unconfirmed":null`},
		{`"retries":3`, `"retries":-1`}, {`"counts":{`, `"counts":null,"counts":{`},
		{"}}", "}}{}"}, {"}}", "}"}, {"}}", "}}" + strings.Repeat(" ", 2048)},
	} {
		body := strings.Replace(fixture, pair[0], pair[1], 1)
		if body == fixture || decodeAdapterSnapshot([]byte(body)) != nil {
			t.Errorf("expected rejection of %q", pair[1])
		}
	}
	for _, tc := range []struct {
		state, result string
		age           int64
		want          string
	}{
		{"starting", "", 0, "starting"}, {"connecting", "", 0, "starting"},
		{"ready", "accepted", 45000, "running"}, {"busy", "applied", -5000, "running"},
		{"idle", "idle", 45001, "stale"}, {"idle", "idle", -5001, "stale"},
		{"stopped", "idle", 70000, "stopped"}, {"failed", "failed", 70000, "failed"},
		{"backoff", "pending", 0, "degraded"}, {"idle", "rejected", 0, "degraded"}, {"connecting", "failed", 0, "degraded"},
	} {
		s := strings.Replace(adapterFixture(now-tc.age), "ready", tc.state, 1)
		s = strings.Replace(s, "pending", tc.result, 1)
		if got := adapterHealth(decodeAdapterSnapshot([]byte(s)), now); got != tc.want {
			t.Errorf("%v got %s", tc, got)
		}
	}
}

func TestWorkflowAdaptersPrivateFilesAndIsolation(t *testing.T) {
	root := adapterTestRoot(t)
	aliases := []string{"data", "directory", "public", "symlink", "hardlink", "valid"}
	t.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", strings.Join(aliases, ","))
	m := configuredAdapterMonitor()
	path := func(name string) string { return filepath.Join(root, ".streambridge-adapter-"+name+".json") }
	fixture := adapterFixture(200000)
	if err := os.Mkdir(path("directory"), 0700); err != nil {
		t.Fatal(err)
	}
	external := writeAdapterFixture(t, t.TempDir(), "data", fixture)
	if err := os.Symlink(external, path("symlink")); err != nil && runtime.GOOS != "windows" {
		t.Fatal(err)
	}
	if err := os.Link(external, path("hardlink")); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(writeAdapterFixture(t, root, "public", fixture), 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(external, path("data")); err != nil {
		t.Fatal(err)
	}
	writeAdapterFixture(t, root, "valid", fixture+strings.Repeat(" ", adapterSnapshotLimit-len(fixture)))
	req := httptest.NewRequest("GET", adapterEndpoint, nil)
	rows := m.read(req, 200000)
	if len(rows) != len(aliases) {
		t.Fatal("wrong alias count")
	}
	for i, row := range rows {
		if row["alias"] != aliases[i] || (row["health"] == "running") != (i == len(aliases)-1) {
			t.Errorf("alias #%d returned %v", i, row["health"])
		}
	}
	if err := os.Remove(path("data")); err != nil {
		t.Fatal(err)
	}
	writeAdapterFixture(t, root, "data", fixture)
	if m.read(req, 200000)[0]["health"] != "running" {
		t.Fatal("file recovery did not clear error")
	}
	m.mu.Lock()
	out := httptest.NewRecorder()
	m.serve(out, req)
	m.mu.Unlock()
	if out.Code != 429 {
		t.Fatal("concurrent scans must fail fast")
	}
}

func BenchmarkWorkflowAdapterRead(b *testing.B) {
	for _, count := range []int{1, 32} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			root := adapterTestRoot(b)
			now := time.Now().UnixMilli()
			var aliases []string
			for i := range count {
				alias := fmt.Sprintf("edge-%02d", i)
				aliases = append(aliases, alias)
				writeAdapterFixture(b, root, alias, adapterFixture(now))
			}
			b.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", strings.Join(aliases, ","))
			m := configuredAdapterMonitor()
			req := httptest.NewRequest("GET", adapterEndpoint, nil)
			b.ReportAllocs()
			for b.Loop() {
				rows := m.read(req, now)
				if len(rows) != count || rows[count-1]["health"] != "running" {
					b.Fatal("snapshot read failed")
				}
			}
		})
	}
}
