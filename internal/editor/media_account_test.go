package editor

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/app"
)

func TestMediaAccountGrantsAndHistoryRoutes(t *testing.T) {
	s := historyEditor(t)
	s.readOnlyCode = rand.Text()
	viewer := monitorAccount{ID: "replay", Role: "viewer", Code: rand.Text(), HistoryRead: []string{"history"}}
	live := monitorAccount{ID: "live", Role: "viewer", Code: rand.Text(), Streams: []string{"history/mask", "history#door"}}
	observer := monitorAccount{ID: "state", Role: "observer", Code: rand.Text(), Streams: []string{"history"}}
	accounts := []monitorAccount{viewer, live, observer}
	if !app.Lite {
		accounts = append(accounts, monitorAccount{ID: "service", Role: "integration", Code: rand.Text(), Recordings: []string{"history#door"}})
	}
	raw, _ := json.Marshal(accounts)
	if err := s.ConfigureAccounts(string(raw)); err != nil {
		t.Fatal(err)
	}
	request := func(method, path, code string, want int) string {
		t.Helper()
		r := httptest.NewRequest(method, s.Address()+path, nil)
		if code != "" {
			r.Header.Set("Authorization", "Bearer "+code)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned %d, expected %d", method, path, w.Code, want)
		}
		return w.Body.String()
	}
	history := "/api/source-history?source=history"
	for _, account := range accounts[1:] {
		request(http.MethodGet, history, account.Code, http.StatusForbidden)
		request(http.MethodGet, "/api/source-history/replay?source=history", account.Code, http.StatusForbidden)
		request(http.MethodGet, recordingFilesPath+"?source=history%23door", account.Code, http.StatusForbidden)
	}
	request(http.MethodGet, history, "", http.StatusUnauthorized)
	request(http.MethodGet, history, s.readOnlyCode, http.StatusOK)
	request(http.MethodGet, history, viewer.Code, http.StatusOK)
	s.historyIndexMu.Lock()
	request(http.MethodGet, history, viewer.Code, http.StatusTooManyRequests)
	s.historyIndexMu.Unlock()
	request(http.MethodGet, "/api/source-history/replay?source=history", viewer.Code, http.StatusNoContent)
	request(http.MethodPost, history, viewer.Code, http.StatusForbidden)
	request(http.MethodGet, "/api/preview?source=history", viewer.Code, http.StatusForbidden)
	request(http.MethodGet, recordingFilesPath+"?source=history", viewer.Code, http.StatusForbidden)
	request(http.MethodGet, recordingFilesPath+"?source=history", s.readOnlyCode, http.StatusForbidden)
	for _, query := range []string{"source=history&source=plain", "source=history&source=history", "source=history%23door", "source=history%2Fmask", "source=plain", "source=history&unknown=1", "source=history&seconds=1&seconds=2", "source=history&offset_seconds=%ZZ"} {
		request(http.MethodGet, "/api/source-history?"+query, viewer.Code, http.StatusForbidden)
	}
	request(http.MethodGet, "/api/source-history/replay?source=history&format=preview&seconds=61", viewer.Code, http.StatusBadRequest)
	if body := request(http.MethodGet, "/api/status", viewer.Code, http.StatusOK); !strings.Contains(body, "\"history\":[\"history\"]") ||
		!strings.Contains(body, "\"streams\":[]") || strings.Contains(body, "recordings") || strings.Contains(body, "plain") {
		t.Fatal("history-only account saw live, recording or unrelated information")
	}
}

func TestMediaAccountGrantValidation(t *testing.T) {
	s := testEditor(t)
	valid := monitorAccount{ID: "watch", Role: "viewer", Code: rand.Text(), HistoryRead: []string{"only"}}
	for _, check := range []struct {
		mutate func(*monitorAccount)
		ok     bool
	}{
		{func(*monitorAccount) {}, true},
		{func(a *monitorAccount) { a.HistoryRead = []string{"only", "only"} }, false},
		{func(a *monitorAccount) { a.HistoryRead = []string{"only/filter"} }, false},
		{func(a *monitorAccount) { a.HistoryRead = []string{"only#view"} }, false},
		{func(a *monitorAccount) { a.Role = "observer"; a.Streams = []string{"only"} }, false},
		{func(a *monitorAccount) { a.Role = "integration"; a.Workflows = []string{"workflow"} }, false},
		{func(a *monitorAccount) { a.Recordings = []string{"only"} }, false},
		{func(a *monitorAccount) { a.HistoryRead = nil; a.RecordingRead = []string{"only#view"} }, !app.Lite},
		{func(a *monitorAccount) { a.RecordingRead = []string{"only/filter"} }, false},
		{func(a *monitorAccount) { a.RecordingRead = []string{"*"} }, false},
		{func(a *monitorAccount) { a.RecordingRead = []string{"only#view", "only#view"} }, false},
	} {
		account := valid
		check.mutate(&account)
		raw, _ := json.Marshal([]monitorAccount{account})
		if err := s.ConfigureAccounts(string(raw)); (err == nil) != check.ok {
			t.Fatalf("grant validation unexpectedly returned %v", err)
		}
	}
}
