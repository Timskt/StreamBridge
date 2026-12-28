package editor

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/status"
)

func TestScopedMonitoring(t *testing.T) {
	server := testEditor(t)
	server.snapshot = func() status.Snapshot {
		return status.Snapshot{Running: true, Sources: []status.Source{
			{ID: "north", State: "streaming", Video: status.Video{Width: 3840}, VirtualChannels: []status.VirtualChannel{{ID: "door", Width: 480, Height: 270, Active: true}, {ID: "private"}}, Targets: []status.Target{{ID: "private"}}},
			{ID: "private"},
		}}
	}
	viewer, observer := rand.Text(), rand.Text()
	accounts := []monitorAccount{{ID: "desk", Code: viewer, Role: "viewer", Streams: []string{"north#door", "north/mask"}}, {ID: "stats", Code: observer, Role: "observer", Streams: []string{"north"}}}
	data, err := json.Marshal(accounts)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.ConfigureAccounts(string(data)); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, code string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, server.Address()+path, nil)
		req.Header.Set("Authorization", "Bearer "+code)
		req.Header.Set("Origin", server.Address())
		w := httptest.NewRecorder()
		server.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s got %d want %d", method, path, w.Code, want)
		}
		body := w.Body.String()
		for _, hidden := range []string{viewer, observer, "private", "targets", "virtual_channels", "rtsp_url"} {
			if strings.Contains(body, hidden) {
				t.Fatal("unrelated account or source data in response")
			}
		}
		return body
	}
	for _, code := range []string{viewer, observer} {
		request("GET", "/api/config", code, http.StatusOK)
		for _, path := range []string{"/api/history", "/api/metrics", "/api/diagnostics", "/api/virtual-channels", "/api/source-history", "/api/assets/content", "/api/workflow", "/api/variables", "/api/bundle/export"} {
			request("GET", path, code, 403)
		}
		for _, path := range []string{"/api/preview?source=north%23door", "/api/director", "/api/save", "/api/recording/trigger"} {
			request("POST", path, code, 403)
		}
	}
	if body := request("GET", "/api/status", viewer, 200); !strings.Contains(body, "north#door") || !strings.Contains(body, "480") || strings.Contains(body, "3840") {
		t.Fatal("incorrect viewer status scope")
	}
	if body := request("GET", "/api/status", observer, 200); strings.Contains(body, "door") || !strings.Contains(body, "3840") {
		t.Fatal("incorrect observer scope")
	}
	for _, path := range []string{"/api/preview", "/api/snapshot"} {
		// No gateway is attached. An authorized GET reaches the runtime handler.
		request("GET", path+"?source=north%23door", viewer, 409)
		request("GET", path+"?source=north%2Fmask", viewer, 409)
		request("GET", path+"?source=north", observer, 403)
		for _, q := range []string{"", "?source=north", "?source=north%23private", "?source=north%23door&source=north", "?source=north%2Fmask%2Fother"} {
			request("GET", path+q, viewer, 403)
		}
	}
}

func TestMonitorAccountValidation(t *testing.T) {
	s := testEditor(t)
	s.readOnlyCode = rand.Text()
	good := monitorAccount{ID: "desk", Code: rand.Text(), Role: "observer", Streams: []string{"north"}}
	for _, mutate := range []func(*monitorAccount){
		func(a *monitorAccount) { a.Code = s.code }, func(a *monitorAccount) { a.Code = s.readOnlyCode },
		func(a *monitorAccount) { a.Code = "" }, func(a *monitorAccount) { a.Role = "editor" }, func(a *monitorAccount) { a.ID = "" },
		func(a *monitorAccount) { a.Streams = nil }, func(a *monitorAccount) { a.Streams = []string{"north", "north"} },
		func(a *monitorAccount) { a.Streams = []string{"north#door/mask"} }, func(a *monitorAccount) { a.Streams = []string{"*"} },
	} {
		account := good
		mutate(&account)
		data, _ := json.Marshal([]monitorAccount{account})
		if err := s.ConfigureAccounts(string(data)); err == nil || strings.Contains(err.Error(), good.Code) {
			t.Fatal("invalid account accepted or leaked")
		}
	}
	repeated, _ := json.Marshal([]monitorAccount{good, good})
	for _, raw := range []string{string(repeated), "[]", "null", "[{}]{}", strings.Repeat(" ", 65537)} {
		if s.ConfigureAccounts(raw) == nil {
			t.Fatal("invalid accounts accepted")
		}
	}
}
