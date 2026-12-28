package editor

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"streambridge/internal/app"
)

func workflowRequest(s *Server, method, body string) *http.Request {
	request := httptest.NewRequest(method, s.Address()+"/api/workflow", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+s.Code())
	request.Header.Set("Origin", s.Address())
	request.Header.Set("Content-Type", "application/json")
	return request
}

func TestWorkflowEndpointRequiresAuthenticationAndSameOrigin(t *testing.T) {
	s := testEditor(t)
	for _, test := range []struct {
		name   string
		change func(*http.Request)
		want   int
	}{
		{"missing authorization", func(r *http.Request) { r.Header.Del("Authorization") }, http.StatusUnauthorized},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "http://attacker.invalid") }, http.StatusForbidden},
		{"cross site", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := workflowRequest(s, http.MethodGet, "")
			test.change(request)
			response := httptest.NewRecorder()
			s.workflowAPI(response, request)
			if response.Code != test.want || strings.Contains(response.Body.String(), s.Code()) {
				t.Fatalf("workflow GET returned %d, want %d: %s", response.Code, test.want, response.Body.String())
			}
		})
	}
	request := workflowRequest(s, http.MethodGet, "")
	request.Header.Del("Origin")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	response := httptest.NewRecorder()
	s.workflowAPI(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("same-origin browser GET returned %d: %s", response.Code, response.Body.String())
	}
}

func TestWorkflowEndpointListsBoundedNodesAndTriggersVariable(t *testing.T) {
	if app.Lite {
		t.Skip("workflow variable action requires standard edition")
	}
	s := testEditor(t)
	response := httptest.NewRecorder()
	s.workflowAPI(response, workflowRequest(s, http.MethodGet, ""))
	if response.Code != http.StatusOK {
		t.Fatalf("workflow GET returned %d: %s", response.Code, response.Body.String())
	}
	var listing struct {
		Nodes []struct {
			ID      string `json:"id"`
			Enabled bool   `json:"enabled"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listing); err != nil || len(listing.Nodes) != 3 {
		t.Fatalf("workflow listing was %+v, %v", listing, err)
	}

	body := `{"operation":"trigger","event_id":"editor-event-1","node_id":"set_variable","payload":{"namespace":"business","key":"workflow_state","type":"string","value":"ready","ttl_seconds":60}}`
	response = httptest.NewRecorder()
	s.workflowAPI(response, workflowRequest(s, http.MethodPost, body))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"success":true`) || strings.Contains(response.Body.String(), "ready") {
		t.Fatalf("workflow trigger returned %d or reflected payload: %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	s.workflowAPI(response, workflowRequest(s, http.MethodPost, body))
	if response.Code != http.StatusConflict {
		t.Fatalf("duplicate workflow event returned %d: %s", response.Code, response.Body.String())
	}

	request := variableRequest(s, http.MethodGet, "/api/variables?namespace=business&key=workflow_state", "")
	response = httptest.NewRecorder()
	s.variables(response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"value":"ready"`) {
		t.Fatalf("workflow variable was not committed: %d %s", response.Code, response.Body.String())
	}
}

func TestWorkflowEndpointRejectsMalformedAndUnknownCommands(t *testing.T) {
	s := testEditor(t)
	for _, body := range []string{
		`{"operation":"unknown","event_id":"e","node_id":"set_variable"}`,
		`{"operation":"trigger","event_id":"e","node_id":"unknown"}`,
		`{"operation":"trigger","event_id":"e","node_id":"set_variable","extra":true}`,
		`{"operation":"trigger","event_id":"e","node_id":"set_variable","payload":{"namespace":"web","key":"x","type":"string","value":"x"}}`,
	} {
		response := httptest.NewRecorder()
		s.workflowAPI(response, workflowRequest(s, http.MethodPost, body))
		if response.Code != http.StatusBadRequest && response.Code != http.StatusUnprocessableEntity {
			t.Fatalf("malformed workflow body returned %d: %s", response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), "set_variable") || strings.Contains(response.Body.String(), s.Code()) {
			t.Fatalf("workflow error reflected internal or secret data: %s", response.Body.String())
		}
	}
}

func TestWorkflowDebugValidatesWithoutExecutingOrDeduplicating(t *testing.T) {
	s := testEditor(t)
	body := `{"operation":"debug","node_id":"recording_trigger","payload":{"source":"camera"}}`
	response := httptest.NewRecorder()
	s.workflowAPI(response, workflowRequest(s, http.MethodPost, body))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "\"side_effects\":false") || !strings.Contains(response.Body.String(), "\"valid\":true") {
		t.Fatalf("workflow debug returned %d: %s", response.Code, response.Body.String())
	}
	invalid := `{"operation":"debug","event_id":"debug-event-2","node_id":"recording_trigger","payload":{"source":""}}`
	response = httptest.NewRecorder()
	s.workflowAPI(response, workflowRequest(s, http.MethodPost, invalid))
	if response.Code != http.StatusUnprocessableEntity || strings.Contains(response.Body.String(), "debug-event-2") {
		t.Fatalf("invalid workflow debug returned %d: %s", response.Code, response.Body.String())
	}
}

func TestWorkflowDebugDoesNotRunVariableAction(t *testing.T) {
	if app.Lite {
		t.Skip("workflow variable action requires standard edition")
	}
	s := testEditor(t)
	body := `{"operation":"debug","event_id":"debug-variable-1","node_id":"set_variable","payload":{"namespace":"web","key":"debug_state","type":"string","value":"ready","ttl_seconds":60}}`
	response := httptest.NewRecorder()
	s.workflowAPI(response, workflowRequest(s, http.MethodPost, body))
	if response.Code != http.StatusOK {
		t.Fatalf("workflow variable debug returned %d: %s", response.Code, response.Body.String())
	}
	request := variableRequest(s, http.MethodGet, "/api/variables?namespace=web&key=debug_state", "")
	response = httptest.NewRecorder()
	s.variables(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("workflow debug changed variable state: %d %s", response.Code, response.Body.String())
	}
	invalid := strings.Replace(body, "\"type\":\"string\",\"value\":\"ready\"", "\"type\":\"number\",\"value\":\"ready\"", 1)
	response = httptest.NewRecorder()
	s.workflowAPI(response, workflowRequest(s, http.MethodPost, invalid))
	if response.Code != http.StatusUnprocessableEntity {
		t.Fatalf("workflow debug accepted mismatched variable type: %d %s", response.Code, response.Body.String())
	}
	trigger := strings.Replace(body, "\"operation\":\"debug\"", "\"operation\":\"trigger\"", 1)
	response = httptest.NewRecorder()
	s.workflowAPI(response, workflowRequest(s, http.MethodPost, trigger))
	if response.Code != http.StatusOK {
		t.Fatalf("workflow trigger after debug returned %d: %s", response.Code, response.Body.String())
	}
}
func workflowInputRequest(s *Server, body string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, s.Address()+"/api/workflow/input", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+s.Code())
	request.Header.Set("Content-Type", "application/json")
	return request
}

func TestWorkflowHTTPInputIsBoundedAuthenticatedIdempotentAndAudited(t *testing.T) {
	if app.Lite {
		t.Skip("workflow variable action requires standard edition")
	}
	s := testEditor(t)
	body := "{\"event_id\":\"http-input-1\",\"node_id\":\"set_variable\",\"payload\":{\"namespace\":\"web\",\"key\":\"http_input\",\"type\":\"string\",\"value\":\"accepted\",\"ttl_seconds\":60}}"
	response := httptest.NewRecorder()
	s.ServeHTTP(response, workflowInputRequest(s, body))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "\"accepted\":1") {
		t.Fatalf("workflow HTTP input returned %d: %s", response.Code, response.Body.String())
	}
	response = httptest.NewRecorder()
	s.ServeHTTP(response, workflowInputRequest(s, body))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "重复") {
		t.Fatalf("duplicate HTTP input returned %d: %s", response.Code, response.Body.String())
	}
	request := workflowInputRequest(s, "{\"node_id\":\"set_variable\",\"payload\":{\"namespace\":\"web\",\"key\":\"http_input_2\",\"type\":\"string\",\"value\":\"header\",\"ttl_seconds\":60}}")
	request.Header.Set("X-Idempotency-Key", "http-header-key")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("header idempotency key was not accepted: %d %s", response.Code, response.Body.String())
	}
	unknown := workflowInputRequest(s, "{\"event_id\":\"http-input-unknown\",\"node_id\":\"set_variable\",\"payload\":{},\"extra\":true}")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, unknown)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("unknown HTTP input field returned %d", response.Code)
	}
	oversized := workflowInputRequest(s, "{\"event_id\":\"http-input-big\",\"node_id\":\"set_variable\",\"payload\":{\"value\":\""+strings.Repeat("x", workflowInputLimit)+"\"}}")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, oversized)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("oversized HTTP input returned %d", response.Code)
	}
	crossSite := workflowInputRequest(s, body)
	crossSite.Header.Set("Origin", "http://attacker.invalid")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, crossSite)
	if response.Code != http.StatusForbidden {
		t.Fatalf("cross-site HTTP input returned %d", response.Code)
	}
	missingAuth := workflowInputRequest(s, body)
	missingAuth.Header.Del("Authorization")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, missingAuth)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated HTTP input returned %d", response.Code)
	}
	wrongType := workflowInputRequest(s, body)
	wrongType.Header.Set("Content-Type", "text/plain")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, wrongType)
	if response.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("wrong content type returned %d", response.Code)
	}
	mismatch := workflowInputRequest(s, body)
	mismatch.Header.Set("X-Idempotency-Key", "different-key")
	response = httptest.NewRecorder()
	s.ServeHTTP(response, mismatch)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("idempotency mismatch returned %d", response.Code)
	}
}
