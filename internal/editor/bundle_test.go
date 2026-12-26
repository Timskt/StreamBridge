package editor

import (
	"archive/zip"
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
)

func bundleFixture(t *testing.T, entries ...[2]string) []byte {
	t.Helper()
	var data bytes.Buffer
	writer := zip.NewWriter(&data)
	for _, entry := range entries {
		file, err := writer.Create(entry[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(entry[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func TestSolutionBundleImportPreviewSaveAndConflict(t *testing.T) {
	s := testEditor(t)
	cfg := config.Config{
		SchemaVersion: config.CurrentSchemaVersion,
		SIP:           config.SIPConfig{AdvertisedIP: "127.0.0.1"},
		Sources:       []config.Source{exampleSource("camera")},
		MQTTClients:   []config.MQTTConfig{{Broker: "mqtt://hidden-broker.invalid", ClientID: "edge"}},
	}
	cfg.Sources[0].VirtualChannels = []config.VirtualChannel{{
		ID: "detail", Width: 320, Height: 240,
		Recording: config.RecordingConfig{Directory: t.TempDir(), PostEventSeconds: 2},
	}}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	data := api(t, s, "bundle/export", nil, http.StatusOK)
	revision := s.revision(raw)
	post := func(query, origin string, want int) {
		t.Helper()
		r := localRequest(s, "/api/bundle/import"+query, data)
		r.Header.Set("Content-Type", "application/zip")
		r.Header.Set("X-Config-Revision", revision)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want || bytes.Contains(w.Body.Bytes(), []byte("hidden-broker")) {
			t.Fatalf("bundle import HTTP %d, want %d", w.Code, want)
		}
	}
	post("", "http://wrong.invalid", http.StatusForbidden)
	post("", s.Address(), http.StatusOK)
	afterPreview, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(raw, afterPreview) {
		t.Fatal("preview changed the configuration file")
	}
	post("?mode=save", s.Address(), http.StatusOK)
	savedRaw, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := config.ParseTemplate(savedRaw)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.MQTTClients) != 1 || saved.MQTTClients[0].Broker != "${MQTT_1_BROKER}" || saved.MQTTClients[0].Username != "" || saved.MQTTClients[0].Password != "" || saved.Sources[0].URL != "${CAMERA_URL}" {
		t.Fatal("import did not preserve references or introduced optional credentials")
	}
	if saved.Sources[0].VirtualChannels[0].Recording.Directory != "${CAMERA_1_VIRTUAL_1_RECORDING_DIR}" {
		t.Fatal("bundle did not replace the virtual recording path")
	}
	post("?mode=save", s.Address(), http.StatusConflict)
	api(t, s, "restore", &document{Restore: revision, Revision: s.revision(savedRaw)}, http.StatusOK)
	restored, err := os.ReadFile(s.path)
	if err != nil || !bytes.Equal(restored, raw) {
		t.Fatal("configuration history did not restore the original bytes")
	}
}

func TestSolutionBundleRejectsUnexpectedEntriesAndPlaintext(t *testing.T) {
	manifest := [2]string{"manifest.json", "{\"Format\":\"streambridge-solution-v1\",\"Schema\":1}"}
	cfg := config.Config{SchemaVersion: 1, SIP: config.SIPConfig{AdvertisedIP: "127.0.0.1"}, Sources: []config.Source{exampleSource("camera")}}
	cfg.Sources[0].URL = "rtsp://localhost/fake"
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range [][2]string{{"../gateway.template.yaml", string(raw)}, manifest, {"gateway.template.yaml", string(raw)}} {
		if _, err := parseBundle(bundleFixture(t, manifest, entry)); err == nil {
			t.Fatal("accepted invalid, duplicate or plaintext bundle")
		}
	}
}
