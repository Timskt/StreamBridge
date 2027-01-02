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

func TestDraftOriginalRequiresEditorAndAnUnambiguousPair(t *testing.T) {
	s := testEditor(t)
	s.gateway = &app.Gateway{}
	s.readOnlyCode = rand.Text()
	account := monitorAccount{ID: "viewer", Role: "viewer", Code: rand.Text(), Streams: []string{"local"}}
	data, err := json.Marshal([]monitorAccount{account})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureAccounts(string(data)); err != nil {
		t.Fatal(err)
	}
	check := func(code, query string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, s.Address()+"/api/preview?source=local&trial=1"+query, nil)
		req.Header.Set("Authorization", "Bearer "+code)
		response := httptest.NewRecorder()
		s.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("trial %s: HTTP %d, want %d", query, response.Code, want)
		}
	}
	check(s.readOnlyCode, "&compare_id=a", 403)
	check(account.Code, "&compare_id=a", 403)
	for _, suffix := range []string{"", "&compare_id=a&trial=0", "&compare_id=a&source=other", "&compare_id=a&compare_id=b", "&compare_id=/", "&compare_id=a&format=video", "&compare_id=" + strings.Repeat("a", 65)} {
		check(s.code, suffix, http.StatusBadRequest)
	}
	if !app.Lite && !app.LiteWeb {
		check(s.code, "&compare_id=pair-11", 409)
	}
}

func TestDraftFilterPreviewEndpointValidatesOriginAndPayload(t *testing.T) {
	if app.Lite || app.LiteWeb {
		t.Skip("draft filter preview requires the Standard edition")
	}
	s := testEditor(t)
	s.gateway = &app.Gateway{}
	path := "/api/preview?source=missing"

	request := localRequest(s, path, []byte("{\"source\":\"missing\",\"filter\":{}}"))
	response := httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid preview filter returned %d: %s", response.Code, response.Body.String())
	}

	request = localRequest(s, path, []byte("{\"source\":\"missing\",\"filter\":{\"id\":\"draft\",\"layers\":[]}}"))
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("missing preview source returned %d: %s", response.Code, response.Body.String())
	}

	request = localRequest(s, path, []byte("{\"source\":\"missing\",\"filter\":{\"id\":\"draft\",\"layers\":[]}}"))
	request.Header.Set("Origin", "http://attacker.example")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("foreign-origin preview returned %d", response.Code)
	}

	request = localRequest(s, path, []byte("{\"source\":\"missing\",\"filter\":{\"id\":\"draft\",\"layers\":[]}}"))
	request.Header.Del("Authorization")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated preview returned %d", response.Code)
	}
}

func TestDraftFilterPreviewEndpointRejectsOversizedBody(t *testing.T) {
	if app.Lite || app.LiteWeb {
		t.Skip("draft filter preview requires the Standard edition")
	}
	s := testEditor(t)
	s.gateway = &app.Gateway{}
	body := "{\"source\":\"missing\",\"filter\":{\"id\":\"draft\",\"layers\":[],\"text\":\"" + strings.Repeat("x", 256<<10) + "\"}}"
	response := httptest.NewRecorder()
	s.ServeHTTP(response, localRequest(s, "/api/preview?source=missing", []byte(body)))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("oversized draft preview returned %d: %s", response.Code, response.Body.String())
	}
}
