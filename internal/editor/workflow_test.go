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

	body := `{"operation":"trigger","event_id":"editor-event-1","node_id":"set_variable","payload":{"namespace":"web","key":"workflow_state","type":"string","value":"ready","ttl_seconds":60}}`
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

	request := variableRequest(s, http.MethodGet, "/api/variables?namespace=web&key=workflow_state", "")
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
