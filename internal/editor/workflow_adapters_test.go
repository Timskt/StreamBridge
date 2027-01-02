package editor

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"streambridge/internal/app"
)

const adapterEndpoint = "/api/workflow/adapters"

func TestWorkflowAdaptersDisabled(t *testing.T) {
	s := testEditor(t)
	t.Setenv("STREAMBRIDGE_TELEMETRY_STATUS", t.TempDir())
	t.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", "")
	if configuredAdapterMonitor() != nil {
		t.Fatal("default enabled")
	}
	t.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", "example")
	if app.Lite && configuredAdapterMonitor() != nil {
		t.Fatal("Lite enabled adapter status")
	}
	if app.Lite {
		s.gateway = &app.Gateway{}
	}
	r := workflowRequest(s, http.MethodGet, "")
	r.URL.RawQuery = "view=connections"
	auditRequest(t, s, r, http.StatusNotFound)
	for _, path := range []string{"/api/workflow", adapterEndpoint} {
		req := workflowRequest(s, http.MethodGet, "")
		req.URL.Path = path
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if path == adapterEndpoint && rec.Code != 404 || path == "/api/workflow" && rec.Code != 200 ||
			strings.Contains(rec.Body.String(), "adapter_monitor") || strings.Contains(rec.Body.String(), "connections_enabled") {
			t.Fatalf("standalone %s response status %d", path, rec.Code)
		}
	}
}

func adapterTestRoot(t testing.TB) string {
	t.Helper()
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_TELEMETRY_STATUS", root)
	return root
}

func adapterFixture(now int64) string {
	return fmt.Sprintf(`{"schema":1,"adapter":"relay","protocol":"amqp","direction":"input","state":"ready","stage":"receive","started_ms":1,"updated_ms":%d,"last_success_ms":0,"last_error_ms":0,"last_error_stage":"","last_error":"","last_duration_ms":0,"retry_at_ms":0,"last_result":"pending","inflight":0,"peak":1,"counts":{"pending":12,"ack_sent":10,"disconnects":1,"retries":3,"unconfirmed":2,"received":9223372036854775807}}`, now)
}

func writeAdapterFixture(t testing.TB, root, name, body string) string {
	t.Helper()
	path := filepath.Join(root, ".streambridge-adapter-"+name+".json")
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestWorkflowAdaptersAccessAndIsolation(t *testing.T) {
	if app.Lite {
		t.Skip("Standard only")
	}
	root := adapterTestRoot(t)
	t.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", "ok,missing,bad,old,huge,legacy")
	s := testEditor(t)
	s.adapterMonitor = configuredAdapterMonitor()
	s.readOnlyCode = rand.Text()
	for _, role := range []string{"viewer", "observer", "integration"} {
		s.accounts = append(s.accounts, monitorAccount{ID: role, Role: role, Code: rand.Text()})
	}
	now := time.Now().UnixMilli()
	fixture := adapterFixture(now)
	writeAdapterFixture(t, root, "ok", fixture)
	writeAdapterFixture(t, root, "hidden-marker", fixture)
	writeAdapterFixture(t, root, "old", adapterFixture(now-46000))
	writeAdapterFixture(t, root, "huge", strings.Repeat("x", 2049))
	writeAdapterFixture(t, root, "bad", strings.Replace(fixture, "pending", "hidden-marker", 1))
	writeAdapterFixture(t, root, "legacy", strings.Replace(fixture, `"disconnects":1,`, "", 1))
	request := func(code string) *http.Request {
		req := workflowRequest(s, "GET", "")
		req.URL.Path = adapterEndpoint
		req.Header.Set("Authorization", "Bearer "+code)
		return req
	}
	check := func(req *http.Request, want int) *httptest.ResponseRecorder {
		t.Helper()
		out := httptest.NewRecorder()
		s.ServeHTTP(out, req)
		if out.Code != want || out.Header().Get("Cache-Control") != "no-store" || out.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("unexpected adapter response %d, want %d", out.Code, want)
		}
		for _, hidden := range []string{s.Code(), s.readOnlyCode, root, "hidden-marker", ".streambridge-adapter-", "STREAMBRIDGE_"} {
			if strings.Contains(out.Body.String(), hidden) {
				t.Fatal("untrusted data reached response")
			}
		}
		return out
	}
	check(request(""), 401)
	check(request(s.readOnlyCode), 403)
	for _, account := range s.accounts {
		check(request(account.Code), 403)
	}
	for key, value := range map[string]string{"Origin": "https://example.invalid", "Sec-Fetch-Site": "cross-site"} {
		req := request(s.Code())
		req.Header.Set(key, value)
		check(req, 403)
	}
	req := request(s.Code())
	req.Header.Add("Origin", s.Address())
	check(req, 403)
	req = request(s.Code())
	req.Host = "example.invalid"
	check(req, 403)
	for _, method := range []string{"POST", "PUT", "DELETE", "OPTIONS", "HEAD"} {
		req := request(s.Code())
		req.Method = method
		check(req, 405)
	}
	req = request(s.Code())
	req.ContentLength = 1
	check(req, 400)
	req = request(s.Code())
	req.URL.RawQuery = "alias=hidden-marker"
	check(req, 400)
	listing := check(workflowRequest(s, "GET", ""), 200)
	if !strings.Contains(listing.Body.String(), `"adapter_monitor":true`) || strings.Contains(listing.Body.String(), "ack_sent") {
		t.Fatal("old workflow endpoint should only expose the availability flag")
	}
	req = request(s.Code())
	req.Header.Del("Origin")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	out := check(req, 200)
	var view struct{ Adapters []map[string]any }
	if json.Unmarshal(out.Body.Bytes(), &view) != nil || len(view.Adapters) != 6 {
		t.Fatal("expected six aliases")
	}
	for i, health := range []string{"running", "unavailable", "unavailable", "stale", "unavailable", "running"} {
		row := view.Adapters[i]
		if row["health"] != health || row["alias"] != strings.Split(os.Getenv("STREAMBRIDGE_TELEMETRY_ALIASES"), ",")[i] {
			t.Errorf("alias #%d health = %v", i, row["health"])
		}
		if health != "running" && len(row) != 2 {
			t.Fatal("invalid or stale counters reached reader")
		}
	}
	counts := view.Adapters[0]["counts"].(map[string]any)
	if counts["received"] != "9223372036854775807" || counts["unconfirmed"] != "2" || counts["disconnects"] != "1" || view.Adapters[5]["counts"].(map[string]any)["disconnects"] != nil {
		t.Fatal("lost precision or filled in a missing counter")
	}
	if check(request(s.Code()), 429).Header().Get("Retry-After") != "1" {
		t.Fatal("missing rate limit")
	}
}

func TestWorkflowAdaptersRejectInvalidConfiguration(t *testing.T) {
	if app.Lite {
		t.Skip("Standard only")
	}
	root := adapterTestRoot(t)
	s := testEditor(t)
	check := func() {
		t.Helper()
		s.adapterMonitor = configuredAdapterMonitor()
		req := workflowRequest(s, http.MethodGet, "")
		req.URL.Path = adapterEndpoint
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), root) || strings.Contains(rec.Body.String(), "hidden-marker") {
			t.Fatalf("unsafe configuration response %d", rec.Code)
		}
	}
	var names []string
	for i := range 33 {
		names = append(names, fmt.Sprintf("edge%d", i))
	}
	for _, aliases := range []string{"hidden-marker,,a", "hidden-marker,hidden-marker", "a/../../b", "a%2Fb", "a\\b", "_bad", "Upper", "1name", "a,b ", "汉字", strings.Repeat("a", 49), strings.Join(names, ",")} {
		t.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", aliases)
		check()
	}
	t.Setenv("STREAMBRIDGE_TELEMETRY_ALIASES", "hidden-marker")
	for _, dir := range []string{"", ".", "//share/status", "https://example.invalid", root + "/../invalid", filepath.Join(root, "absent")} {
		t.Setenv("STREAMBRIDGE_TELEMETRY_STATUS", dir)
		check()
	}
	t.Setenv("STREAMBRIDGE_TELEMETRY_STATUS", root)
	t.Setenv("STREAMBRIDGE_ASSETS", root)
	check()
	t.Setenv("STREAMBRIDGE_ASSETS", "")
	if runtime.GOOS != "windows" {
		if err := os.Chmod(root, 0750); err != nil {
			t.Fatal(err)
		}
		check()
		if err := os.Chmod(root, 0700); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err == nil {
		t.Setenv("STREAMBRIDGE_TELEMETRY_STATUS", link)
		check()
	}
}
