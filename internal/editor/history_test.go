package editor

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestHistoryTrialAndRestore(t *testing.T) {
	s := testEditor(t)
	cfg := config.Config{SIP: config.SIPConfig{ListenAddress: "127.0.0.1:5060"}, Sources: []config.Source{exampleSource("one")}}
	cfg.Sources[0].Targets[0].Password = "hidden-original"
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	raw = append([]byte("# retained during restore\n"), raw...)
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	initial := current(t, s)
	t.Setenv("GB_USER", "resolved-user")
	t.Setenv("CAMERA_URL", "")
	initial.Config.LogLevel = "warn"
	initial.CheckRuntime = true
	s.gateway = &app.Gateway{}
	api(t, s, "trial", &initial, 422)
	api(t, s, "save", &initial, 422)
	t.Setenv("CAMERA_URL", "rtsp://resolved-camera.invalid/stream")
	api(t, s, "trial", &initial, 200)
	if current(t, s).Revision != initial.Revision || len(s.history) != 0 {
		t.Fatal("trial changed disk or history")
	}
	api(t, s, "save", &initial, 200)
	saved := current(t, s)
	if saved.Revision == initial.Revision {
		t.Fatal("missing revision change")
	}
	var history struct {
		Entries []struct {
			Revision string
			Diff     configPreview
		}
	}
	if err := json.Unmarshal(api(t, s, "history", nil, 200), &history); err != nil {
		t.Fatal(err)
	}
	if len(history.Entries) != 1 || history.Entries[0].Revision != initial.Revision || !history.Entries[0].Diff.Valid || len(history.Entries[0].Diff.Changes) != 1 || history.Entries[0].Diff.Changes[0].Path != "log_level" {
		t.Fatalf("unexpected history %+v", history)
	}
	api(t, s, "restore", &document{Revision: initial.Revision, Restore: initial.Revision}, 409)
	api(t, s, "restore", &document{Revision: saved.Revision, Restore: "missing"}, 404)
	restore := document{Revision: saved.Revision, Restore: initial.Revision}
	t.Setenv("CAMERA_URL", "")
	api(t, s, "restore", &restore, 422)
	t.Setenv("CAMERA_URL", "rtsp://resolved-camera.invalid/stream")
	api(t, s, "restore", &restore, 200)
	got, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(got, raw) || current(t, s).Revision != initial.Revision {
		t.Fatal("restore lost original environment references, comments or credentials")
	}
	restore.Revision, restore.Restore = restore.Restore, restore.Revision
	api(t, s, "restore", &restore, 200)
	if current(t, s).Revision != saved.Revision {
		t.Fatal("could not undo restore")
	}
}

func TestHistoryBoundsAndFutureSchema(t *testing.T) {
	s := testEditor(t)
	for i := range 11 {
		s.remember(strconv.Itoa(i), []byte("history"))
	}
	if len(s.history) != 8 || s.history[7].id != "3" {
		t.Fatal("history count limit failed")
	}
	s.remember("a", make([]byte, 2<<20))
	s.remember("b", make([]byte, 2<<20))
	if len(s.history) != 2 {
		t.Fatal("history byte limit failed")
	}
	for _, version := range []int{-1, config.CurrentSchemaVersion + 1} {
		if err := os.WriteFile(s.path, []byte("schema_version: "+strconv.Itoa(version)), 0600); err != nil {
			t.Fatal(err)
		}
		api(t, s, "config", nil, 400)
		api(t, s, "save", &document{}, 400)
	}
}

func TestFilterImportRequiresSupportedTemplate(t *testing.T) {
	s := testEditor(t)
	for _, tc := range []struct {
		value  string
		status int
	}{
		{`{"id":"safe","layers":[{"type":"mask","width":20,"height":30}]}`, 200},
		{`{"id":"bad","layers":[{"type":"mask","opacity":0.1,"width":20,"height":30}]}`, 422},
		{`{"id":"bad","unknown":1}`, 422},
		{`{"id":"bad"}{}`, 422},
	} {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, localRequest(s, "/api/filter/import", []byte(tc.value)))
		want := tc.status
		if app.Lite {
			want = 403
		}
		if w.Code != want {
			t.Errorf("got %d, want %d", w.Code, want)
		}
	}
	if current(t, s).Revision != "new" {
		t.Fatal("import wrote to disk")
	}
}
