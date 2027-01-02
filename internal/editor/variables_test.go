package editor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"streambridge/internal/app"
	"streambridge/internal/automation"
)

func variableRequest(s *Server, method, path, body string) *http.Request {
	request := httptest.NewRequest(method, s.Address()+path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+s.Code())
	request.Header.Set("Origin", s.Address())
	request.Header.Set("Content-Type", "application/json")
	return request
}

func variableResponse(t *testing.T, s *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	s.variables(response, variableRequest(s, method, path, body))
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("variable response missed no-store: %#v", response.Header())
	}
	if strings.Contains(response.Body.String(), s.Code()) {
		t.Fatal("variable response reflected the editor login code")
	}
	return response
}

func TestVariablesWorkspaceSummariesAndReferences(t *testing.T) {
	if app.Lite {
		t.Skip("variable and workflow stores are standard-only")
	}
	s := testEditor(t)
	for _, body := range []string{
		`{"operation":"set","key":"counter","type":"number","value":9007199254740993,"ttl_seconds":60}`,
		`{"operation":"set","key":"description","type":"string","value":"` + strings.Repeat("温", 80) + `","ttl_seconds":60}`,
	} {
		if response := variableResponse(t, s, http.MethodPost, "/api/variables", body); response.Code != http.StatusOK {
			t.Fatalf("write returned %d", response.Code)
		}
	}
	const list = "/api/variables?view=keys"
	plain := variableResponse(t, s, http.MethodGet, list, "")
	if plain.Code != http.StatusOK || strings.Contains(plain.Body.String(), "preview") {
		t.Fatal("default listing sent variable previews")
	}
	preview := variableResponse(t, s, http.MethodGet, list+"&preview=1", "")
	var summaries struct{ Keys []automation.VariableKey }
	if preview.Code != http.StatusOK || json.Unmarshal(preview.Body.Bytes(), &summaries) != nil || len(summaries.Keys) != 2 {
		t.Fatal("could not read variable previews")
	}
	if summaries.Keys[0].Key != "counter" || summaries.Keys[0].Preview != "9007199254740993" {
		t.Fatal("counter summary lost precision")
	}
	clipped := summaries.Keys[1].Preview
	if clipped != "\""+strings.Repeat("温", 30)+"…" || len(clipped) > 96 || !utf8.ValidString(clipped) {
		t.Fatal("preview exceeded its byte limit or split a rune")
	}
	for _, path := range []string{list + "&preview=2", list + "&preview=1&preview=1", "/api/variables?view=references&key=*"} {
		if result := variableResponse(t, s, http.MethodGet, path, ""); result.Code != http.StatusBadRequest {
			t.Fatalf("invalid query returned %d", result.Code)
		}
	}
	var revision uint64
	graph := &workflowGraphDefinition{ID: "measure", Name: "温度", Entry: "state", Paused: true, Nodes: []automation.GraphNode{
		{ID: "state", Hysteresis: &automation.WorkflowHysteresis{
			Namespace: "web", Key: "counter", Path: "/temperature", Low: json.RawMessage("27"), High: json.RawMessage("30"), TTLSeconds: 60,
		}, Next: "write"},
		{ID: "write", Action: "set_variable", ValuePath: "/hot", Payload: json.RawMessage(`{"key":"counter","type":"bool","ttl_seconds":30}`), Next: "project"},
		{ID: "project", Script: `value = read("/event/counter")`, Next: "dynamic"},
		{ID: "dynamic", Action: "set_variable"},
	}}
	graphCommand(t, s, workflowGraphCommand{Operation: "save", Revision: &revision, Graph: graph}, http.StatusOK)
	const reference = "/api/variables?view=references&key=counter"
	result := variableResponse(t, s, http.MethodGet, reference, "")
	var refs struct{ Workflows []variableWorkflowReference }
	want := []variableWorkflowReference{
		{ID: "measure", Name: "温度", NodeID: "state", Access: "read_write"},
		{ID: "measure", Name: "温度", NodeID: "write", Access: "write"},
	}
	if result.Code != http.StatusOK || json.Unmarshal(result.Body.Bytes(), &refs) != nil || !slices.Equal(refs.Workflows, want) || strings.Contains(result.Body.String(), "ttl_seconds") {
		t.Fatal("reference listing did not isolate matching workflow metadata")
	}
	other := variableResponse(t, s, http.MethodGet, reference+"&namespace=business", "")
	if other.Code != http.StatusOK || !strings.Contains(other.Body.String(), "[]") {
		t.Fatal("reference listing ignored namespaces")
	}
	for _, path := range []string{reference, list + "&preview=1"} {
		response := httptest.NewRecorder()
		s.variableAPI(response, variableRequest(s, http.MethodGet, path, ""), &monitorAccount{Read: []string{"web:counter"}})
		if response.Code != http.StatusForbidden {
			t.Fatalf("integration account listed variables or references: %d", response.Code)
		}
	}
}

func TestVariablesEndpointRequiresAuthenticationSameOriginAndJSON(t *testing.T) {
	s := testEditor(t)
	body := `{"operation":"set","key":"x","type":"bool","value":true,"ttl_seconds":60}`
	for _, test := range []struct {
		name   string
		change func(*http.Request)
		want   int
	}{
		{"missing authorization", func(r *http.Request) { r.Header.Del("Authorization") }, http.StatusUnauthorized},
		{"wrong authorization", func(r *http.Request) { r.Header.Set("Authorization", "Bearer invalid") }, http.StatusUnauthorized},
		{"missing origin", func(r *http.Request) { r.Header.Del("Origin") }, http.StatusForbidden},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "http://foreign.invalid") }, http.StatusForbidden},
		{"cross-site metadata", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
		{"content type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := variableRequest(s, http.MethodPost, "/api/variables", body)
			test.change(request)
			response := httptest.NewRecorder()
			s.variables(response, request)
			want := test.want
			if app.Lite && test.name == "content type" {
				want = http.StatusNotImplemented
			}
			if response.Code != want || strings.Contains(response.Body.String(), "invalid") || strings.Contains(response.Body.String(), s.Code()) {
				t.Fatalf("status %d, want %d, response %s", response.Code, want, response.Body.String())
			}
		})
	}
	if app.Lite {
		request := variableRequest(s, http.MethodGet, "/api/variables?namespace=web", "")
		response := httptest.NewRecorder()
		s.variables(response, request)
		if response.Code != http.StatusNotImplemented || s.variableStore != nil {
			t.Fatalf("Lite handler returned %d or initialized a store", response.Code)
		}
		return
	}
	request := variableRequest(s, http.MethodPut, "/api/variables", "")
	response := httptest.NewRecorder()
	s.variables(response, request)
	if response.Code != http.StatusMethodNotAllowed || response.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("unsupported method returned %d and Allow=%q", response.Code, response.Header().Get("Allow"))
	}
	request = variableRequest(s, http.MethodGet, "/api/variables", "")
	request.Header.Del("Origin")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	response = httptest.NewRecorder()
	s.variables(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("same-origin browser GET returned %d: %s", response.Code, response.Body.String())
	}
}

func TestVariablesEndpointSetGetCASIncrementDeleteAndHistory(t *testing.T) {
	if app.Lite {
		t.Skip("variable store is standard-only")
	}
	s := testEditor(t)
	body := `{"operation":"set","namespace":"web","key":"state","type":"object","value":{"ready":true,"count":1},"ttl_seconds":60}`
	response := variableResponse(t, s, http.MethodPost, "/api/variables", body)
	if response.Code != http.StatusOK {
		t.Fatalf("Set returned %d: %s", response.Code, response.Body.String())
	}
	var setResult struct {
		Variable struct {
			Revision uint64          `json:"revision"`
			Type     string          `json:"type"`
			Value    json.RawMessage `json:"value"`
		} `json:"variable"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &setResult); err != nil || setResult.Variable.Revision != 1 || setResult.Variable.Type != "object" || string(setResult.Variable.Value) != `{"ready":true,"count":1}` {
		t.Fatalf("Set response was %+v, %v", setResult, err)
	}
	path := "/api/variables?" + url.Values{"namespace": {"web"}, "key": {"state"}}.Encode()
	response = variableResponse(t, s, http.MethodGet, path, "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"ready":true`) {
		t.Fatalf("Get returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"compare_and_swap","namespace":"web","key":"state","type":"object","value":{"ready":false},"ttl_seconds":60,"expected_revision":0}`)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"swapped":false`) {
		t.Fatalf("stale CAS returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"compare_and_swap","namespace":"web","key":"state","type":"object","value":{"ready":false},"ttl_seconds":60,"expected_revision":1}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"swapped":true`) || !strings.Contains(response.Body.String(), `"ready":false`) {
		t.Fatalf("successful CAS returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"set","namespace":"web","key":"counter","type":"number","value":3,"ttl_seconds":60}`)
	if response.Code != http.StatusOK {
		t.Fatalf("counter Set returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"increment","namespace":"web","key":"counter","delta":4,"ttl_seconds":60}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"value":7`) {
		t.Fatalf("Increment returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"set","namespace":"web","key":"precise","type":"number","value":9007199254740993,"ttl_seconds":60}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"value":9007199254740993`) || !strings.Contains(response.Body.String(), `"value_json":"9007199254740993"`) {
		t.Fatalf("large integer lost precision: %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodGet, "/api/variables?namespace=web&after=1", "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"operation":"compare_and_swap"`) || !strings.Contains(response.Body.String(), `"operation":"increment"`) {
		t.Fatalf("History returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"delete","namespace":"web","key":"counter"}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"deleted":true`) {
		t.Fatalf("Delete returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodGet, "/api/variables?namespace=web&key=counter", "")
	if response.Code != http.StatusNotFound {
		t.Fatalf("Get after Delete returned %d: %s", response.Code, response.Body.String())
	}
}

func TestVariablesEndpointRejectsMalformedRequestsWithoutReflection(t *testing.T) {
	if app.Lite {
		t.Skip("variable store is standard-only")
	}
	s := testEditor(t)
	for _, test := range []struct {
		name   string
		method string
		path   string
		body   string
		want   int
	}{
		{"bad JSON", http.MethodPost, "/api/variables", "{", http.StatusBadRequest},
		{"trailing JSON", http.MethodPost, "/api/variables", `{"operation":"delete","key":"x"} {}`, http.StatusBadRequest},
		{"unknown field", http.MethodPost, "/api/variables", `{"operation":"delete","key":"x","secret":"hidden"}`, http.StatusBadRequest},
		{"principal injection", http.MethodPost, "/api/variables", `{"operation":"delete","key":"x","principal":"system"}`, http.StatusBadRequest},
		{"empty key", http.MethodPost, "/api/variables", `{"operation":"delete","key":""}`, http.StatusBadRequest},
		{"wrong namespace", http.MethodPost, "/api/variables", `{"operation":"delete","namespace":"ungranted","key":"x"}`, http.StatusForbidden},
		{"missing TTL", http.MethodPost, "/api/variables", `{"operation":"set","key":"x","type":"bool","value":true}`, http.StatusBadRequest},
		{"fractional TTL", http.MethodPost, "/api/variables", `{"operation":"set","key":"x","type":"bool","value":true,"ttl_seconds":1.5}`, http.StatusBadRequest},
		{"overflowing TTL", http.MethodPost, "/api/variables", `{"operation":"set","key":"x","type":"bool","value":true,"ttl_seconds":9223372036854775807}`, http.StatusBadRequest},
		{"type mismatch", http.MethodPost, "/api/variables", `{"operation":"set","key":"x","type":"bool","value":1,"ttl_seconds":60}`, http.StatusUnprocessableEntity},
		{"invalid type", http.MethodPost, "/api/variables", `{"operation":"set","key":"x","type":"unknown","value":1,"ttl_seconds":60}`, http.StatusUnprocessableEntity},
		{"invalid increment", http.MethodPost, "/api/variables", `{"operation":"increment","key":"x","delta":1.5,"ttl_seconds":60}`, http.StatusBadRequest},
		{"invalid operation", http.MethodPost, "/api/variables", `{"operation":"exec","key":"x"}`, http.StatusBadRequest},
		{"query field", http.MethodGet, "/api/variables?key=x&unknown=y", "", http.StatusBadRequest},
		{"query principal", http.MethodGet, "/api/variables?key=x&principal=system", "", http.StatusBadRequest},
		{"duplicate query", http.MethodGet, "/api/variables?key=x&key=y", "", http.StatusBadRequest},
		{"query cursor", http.MethodGet, "/api/variables?after=nope", "", http.StatusBadRequest},
		{"empty query key", http.MethodGet, "/api/variables?key=", "", http.StatusBadRequest},
		{"malformed query", http.MethodGet, "/api/variables?key=%FF%ZZ", "", http.StatusBadRequest},
		{"history namespace", http.MethodGet, "/api/variables?namespace=ungranted", "", http.StatusForbidden},
		{"key and cursor", http.MethodGet, "/api/variables?key=x&after=1", "", http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := variableResponse(t, s, test.method, test.path, test.body)
			if response.Code != test.want || strings.Contains(response.Body.String(), "hidden") {
				t.Fatalf("status %d, want %d, response %s", response.Code, test.want, response.Body.String())
			}
		})
	}
	oversized := `{"operation":"set","key":"x","type":"string","value":"` + strings.Repeat("x", variableRequestLimit) + `","ttl_seconds":60}`
	response := variableResponse(t, s, http.MethodPost, "/api/variables", oversized)
	if response.Code != http.StatusRequestEntityTooLarge || strings.Contains(response.Body.String(), "xxxx") {
		t.Fatalf("oversized request returned %d: %s", response.Code, response.Body.String())
	}
}

func TestVariablesEndpointUsesBoundedLazyStore(t *testing.T) {
	if app.Lite {
		t.Skip("variable store is standard-only")
	}
	s := testEditor(t)
	if s.variableStore != nil {
		t.Fatal("editor initialized variable storage before first request")
	}
	response := variableResponse(t, s, http.MethodGet, "/api/variables?namespace=web", "")
	if response.Code != http.StatusOK || s.variableStore == nil {
		t.Fatalf("History returned %d or failed to initialize the store", response.Code)
	}
	oversized := "{\"operation\":\"set\",\"key\":\"x\",\"type\":\"string\",\"value\":\"" + strings.Repeat("x", 4<<10) + "\",\"ttl_seconds\":60}"
	response = variableResponse(t, s, http.MethodPost, "/api/variables", oversized)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized value returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"set","namespace":"web","key":"ttl","type":"bool","value":true,"ttl_seconds":86401}`)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("out-of-range TTL returned %d: %s", response.Code, response.Body.String())
	}
}

func TestVariablesEndpointConcurrentIncrementRetainsBoundedHistory(t *testing.T) {
	if app.Lite {
		t.Skip("variable store is standard-only")
	}
	s := testEditor(t)
	const workers = 8
	const rounds = 32
	const body = `{"operation":"increment","key":"counter","delta":1,"ttl_seconds":60}`
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range rounds {
				response := variableResponse(t, s, http.MethodPost, "/api/variables", body)
				if response.Code != http.StatusOK {
					t.Errorf("concurrent increment returned %d: %s", response.Code, response.Body.String())
					return
				}
			}
		})
	}
	wg.Wait()
	response := variableResponse(t, s, http.MethodGet, "/api/variables?key=counter", "")
	var result struct{ Variable automation.Variable }
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || string(result.Variable.JSON) != strconv.Itoa(workers*rounds) {
		t.Fatalf("lost HTTP increment: %+v, %v", result, err)
	}
	response = variableResponse(t, s, http.MethodGet, "/api/variables", "")
	var history struct{ Changes []automation.VariableChange }
	if err := json.Unmarshal(response.Body.Bytes(), &history); err != nil || len(history.Changes) != 128 {
		t.Fatalf("unbounded HTTP history: %d changes, %v", len(history.Changes), err)
	}
}

func TestVariablesEndpointQuotaAndExpiry(t *testing.T) {
	if app.Lite {
		t.Skip("variable store is standard-only")
	}
	now := time.Unix(100, 0)
	store, err := automation.NewVariables(automation.VariableLimits{
		Limits:        automation.Limits{MaxEntries: 1, MaxEntryBytes: 128, MaxBytes: 128},
		MaxNamespaces: 1, MaxGrants: 1, MaxTTL: 24 * time.Hour,
	}, map[string]map[string]automation.VariablePermission{
		"web": {"editor": automation.VariableReadWrite},
	}, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	s := testEditor(t)
	s.variableStore = store
	response := variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"set","key":"x","type":"bool","value":true,"ttl_seconds":1}`)
	if response.Code != http.StatusOK {
		t.Fatalf("initial Set returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"set","key":"y","type":"bool","value":true,"ttl_seconds":1}`)
	if response.Code != http.StatusTooManyRequests {
		t.Fatalf("quota Set returned %d: %s", response.Code, response.Body.String())
	}
	now = now.Add(time.Second)
	response = variableResponse(t, s, http.MethodGet, "/api/variables?key=x", "")
	if response.Code != http.StatusNotFound {
		t.Fatalf("expired Get returned %d: %s", response.Code, response.Body.String())
	}
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"set","key":"y","type":"bool","value":true,"ttl_seconds":1}`)
	if response.Code != http.StatusOK {
		t.Fatalf("expired quota remained reserved: %d: %s", response.Code, response.Body.String())
	}
}

func TestVariablesRouteEnforcesEditorAccessPolicy(t *testing.T) {
	s := testEditor(t)
	want := http.StatusOK
	if app.Lite {
		want = http.StatusNotImplemented
	}
	for _, test := range []struct {
		name   string
		change func(*http.Request)
		want   int
	}{
		{"authenticated", func(r *http.Request) {}, want},
		{"unauthenticated", func(r *http.Request) { r.Header.Del("Authorization") }, http.StatusUnauthorized},
		{"untrusted host", func(r *http.Request) { r.Host = "other.invalid:10001" }, http.StatusForbidden},
		{"cross site", func(r *http.Request) { r.Header.Set("Origin", "http://other.invalid") }, http.StatusForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := variableRequest(s, http.MethodGet, "/api/variables", "")
			test.change(request)
			response := httptest.NewRecorder()
			s.ServeHTTP(response, request)
			if response.Code != test.want || response.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("routed status %d, want %d with no-store: %s", response.Code, test.want, response.Body.String())
			}
		})
	}
}

func TestVariablesEndpointIsolatesServerInstances(t *testing.T) {
	if app.Lite {
		t.Skip("variable store is standard-only")
	}
	first := testEditor(t)
	response := variableResponse(t, first, http.MethodPost, "/api/variables", `{"operation":"set","key":"local","type":"string","value":"temporary","ttl_seconds":60}`)
	if response.Code != http.StatusOK {
		t.Fatalf("Set returned %d: %s", response.Code, response.Body.String())
	}
	second := testEditor(t)
	response = variableResponse(t, second, http.MethodGet, "/api/variables?key=local", "")
	if response.Code != http.StatusNotFound || first.variableStore == second.variableStore {
		t.Fatalf("variables escaped their server instance: %d: %s", response.Code, response.Body.String())
	}
}

func TestVariableNamespaceAPIObservationAndCancellation(t *testing.T) {
	if app.Lite {
		t.Skip("variable store is standard-only")
	}
	s := testEditor(t)
	request := func(path string) *httptest.ResponseRecorder {
		return variableResponse(t, s, http.MethodGet, path, "")
	}
	namespaces := request("/api/variables?view=namespaces")
	if namespaces.Code != http.StatusOK || !strings.Contains(namespaces.Body.String(), `"namespace":"camera"`) || !strings.Contains(namespaces.Body.String(), `"namespace":"business"`) {
		t.Fatalf("namespace list: %d %s", namespaces.Code, namespaces.Body)
	}
	response := variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"increment","namespace":"business","key":"counter","delta":9007199254740993,"ttl_seconds":60}`)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"revision_text":"1"`) {
		t.Fatalf("increment: %d %s", response.Code, response.Body)
	}
	for namespace, expected := range map[string]string{"camera": `"keys":[]`, "business": `"key":"counter"`} {
		keys := request("/api/variables?view=keys&namespace=" + namespace + "&prefix=co")
		if keys.Code != http.StatusOK || !strings.Contains(keys.Body.String(), expected) || strings.Contains(keys.Body.String(), "9007199254740993") {
			t.Fatalf("key list leaked value or crossed namespace: %d %s", keys.Code, keys.Body)
		}
	}
	type feed struct {
		Epoch   string               `json:"epoch"`
		Cursor  string               `json:"cursor"`
		Pruned  string               `json:"pruned"`
		Reset   bool                 `json:"reset"`
		Gap     bool                 `json:"gap"`
		Changes []variableChangeView `json:"changes"`
	}
	readFeed := func(response *httptest.ResponseRecorder) feed {
		t.Helper()
		var result feed
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil || response.Code != http.StatusOK {
			t.Fatalf("invalid feed: %d %s %v", response.Code, response.Body, err)
		}
		return result
	}
	path := "/api/variables?view=changes&namespace=business"
	initial := readFeed(request(path))
	if initial.Cursor != "1" || initial.Pruned != "0" || initial.Epoch == "" || len(initial.Changes) != 1 || initial.Changes[0].Value.ValueJSON != "9007199254740993" {
		t.Fatalf("unexpected history: %+v", initial)
	}
	if reset := readFeed(request(path + "&epoch=earlier&after=1")); !reset.Gap || !reset.Reset || len(reset.Changes) != 1 {
		t.Fatalf("missing restart gap: %+v", reset)
	}
	if response := request(path + "&wait=1&after=1"); response.Code != http.StatusBadRequest {
		t.Fatalf("wait without epoch returned %d", response.Code)
	}
	startWatch := func(cursor string) (context.CancelFunc, <-chan *httptest.ResponseRecorder) {
		query := path + "&wait=1&epoch=" + url.QueryEscape(initial.Epoch) + "&after=" + cursor
		r := variableRequest(s, http.MethodGet, query, "")
		ctx, cancel := context.WithCancel(r.Context())
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			result := httptest.NewRecorder()
			s.ServeHTTP(result, r.WithContext(ctx))
			done <- result
		}()
		deadline := time.Now().Add(time.Second)
		for len(variableObservationSlots) == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if len(variableObservationSlots) == 0 {
			cancel()
			t.Fatal("observer did not enter the bounded wait")
		}
		return cancel, done
	}
	cancel, wait := startWatch("1")
	defer cancel()
	response = variableResponse(t, s, http.MethodPost, "/api/variables", `{"operation":"increment","namespace":"business","key":"counter","delta":1,"ttl_seconds":60}`)
	if response.Code != http.StatusOK {
		t.Fatalf("write did not commit: %d %s", response.Code, response.Body)
	}
	select {
	case response := <-wait:
		change := readFeed(response)
		if change.Cursor != "2" || len(change.Changes) != 1 || change.Changes[0].Value.ValueJSON != "9007199254740994" {
			t.Fatalf("observer missed exact increment: %+v", change)
		}
	case <-time.After(time.Second):
		t.Fatal("write failed to wake blocked HTTP reader")
	}
	cancel, wait = startWatch("2")
	cancel()
	select {
	case response := <-wait:
		if response.Body.Len() != 0 || len(variableObservationSlots) != 0 {
			t.Fatalf("cancelled observer retained its slot or wrote a page: %s", response.Body)
		}
	case <-time.After(time.Second):
		t.Fatal("request cancellation left the HTTP reader blocked")
	}
}
