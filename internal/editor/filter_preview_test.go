package editor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/app"
)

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
