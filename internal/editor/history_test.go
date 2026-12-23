package editor

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"sync"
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
	address := s.listener.Addr().String()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = ListenWithCodeAt(s.path, address, "restart-login-code")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.gateway = &app.Gateway{}
	saved := current(t, s)
	if saved.Revision == initial.Revision {
		t.Fatal("missing revision change")
	}
	historicalRevision := s.revision(raw)
	protected, err := os.ReadFile(s.historyPath())
	if err != nil || bytes.Contains(protected, []byte("hidden-original")) {
		t.Fatal("persisted history exposed the stored camera credential")
	}
	if runtime.GOOS != "windows" {
		for _, path := range []string{s.historyPath(), s.historyKeyPath()} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm()&0077 != 0 {
				t.Fatalf("history file permissions are too broad: %s", path)
			}
		}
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
	if len(history.Entries) != 1 || history.Entries[0].Revision != historicalRevision || !history.Entries[0].Diff.Valid || len(history.Entries[0].Diff.Changes) != 1 || history.Entries[0].Diff.Changes[0].Path != "log_level" {
		t.Fatalf("unexpected history %+v", history)
	}
	api(t, s, "restore", &document{Revision: initial.Revision, Restore: initial.Revision}, 409)
	api(t, s, "restore", &document{Revision: saved.Revision, Restore: "missing"}, 404)
	restore := document{Revision: saved.Revision, Restore: historicalRevision}
	t.Setenv("CAMERA_URL", "")
	api(t, s, "restore", &restore, 422)
	t.Setenv("CAMERA_URL", "rtsp://resolved-camera.invalid/stream")
	api(t, s, "restore", &restore, 200)
	got, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(got, raw) || current(t, s).Revision != historicalRevision {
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

func TestHistoryRejectsTamperedCiphertext(t *testing.T) {
	s := testEditor(t)
	cfg := config.Config{
		LogLevel: "info", SIP: config.SIPConfig{ListenAddress: "127.0.0.1:5060", AdvertisedIP: "127.0.0.1", RTPPortMin: 30000, RTPPortMax: 30100},
		Sources: []config.Source{exampleSource("camera")},
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	doc := current(t, s)
	doc.Config.LogLevel = "warn"
	api(t, s, "save", &doc, 200)
	sealed, err := os.ReadFile(s.historyPath())
	if err != nil || len(sealed) < 40 {
		t.Fatal("missing encrypted history")
	}
	sealed[len(sealed)-1] ^= 0xff
	if err := os.WriteFile(s.historyPath(), sealed, 0600); err != nil {
		t.Fatal(err)
	}
	address := s.listener.Addr().String()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenWithCodeAt(s.path, address, "restart-login-code"); err == nil {
		t.Fatal("loaded tampered configuration history")
	}
}

func TestConcurrentHistoryReadsAndSaves(t *testing.T) {
	s := testEditor(t)
	cfg := config.Config{
		LogLevel: "info",
		SIP:      config.SIPConfig{ListenAddress: "127.0.0.1:5060"},
		Sources:  []config.Source{exampleSource("camera")},
	}
	original, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, original, 0600); err != nil {
		t.Fatal(err)
	}
	revision := s.revision(original)
	first := cfg
	first.LogLevel = "warn"
	second := cfg
	second.LogLevel = "debug"
	firstData, err := yaml.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	secondData, err := yaml.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	readerFailures := make(chan error, 1)
	var readers sync.WaitGroup
	readers.Add(1)
	go func() {
		defer readers.Done()
		<-start
		for range 200 {
			response := httptest.NewRecorder()
			s.listHistory(response, cfg, revision)
			if response.Code != 200 {
				readerFailures <- errors.New("history read failed")
				return
			}
		}
	}()
	for _, data := range [][]byte{firstData, secondData} {
		go func(data []byte) {
			<-start
			results <- s.save(data, revision)
		}(data)
	}
	close(start)
	var saved, conflict int
	for range 2 {
		err := <-results
		switch {
		case err == nil:
			saved++
		case errors.Is(err, errConflict):
			conflict++
		default:
			t.Fatalf("concurrent save failed: %v", err)
		}
	}
	readers.Wait()
	select {
	case err := <-readerFailures:
		t.Fatal(err)
	default:
	}
	if saved != 1 || conflict != 1 {
		t.Fatalf("saved=%d conflicts=%d, want one each", saved, conflict)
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
