package editor

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"time"

	"gopkg.in/yaml.v3"
)

const maxBundleBytes = 8 << 20

type bundleManifest struct {
	Format       string
	Schema       int
	Created      time.Time
	Sources      int
	Filters      int
	Virtual      int
	MQTTClients  int
	Credentials  string
	ExternalData string
}

func (s *Server) exportBundle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "请使用 GET")
		return
	}
	cfg, _, err := s.read()
	if err != nil {
		fail(w, http.StatusBadRequest, "当前配置不可读，请先修复配置")
		return
	}
	template(&cfg)
	data, err := yaml.Marshal(cfg)
	if err != nil || len(data) > maxBundleBytes {
		fail(w, http.StatusRequestEntityTooLarge, "脱敏配置超过方案包大小上限")
		return
	}
	virtual := 0
	for _, source := range cfg.Sources {
		virtual += len(source.VirtualChannels)
	}
	manifest, err := json.MarshalIndent(bundleManifest{
		Format: "streambridge-solution-v1", Schema: cfg.SchemaVersion, Created: time.Now().UTC(),
		Sources: len(cfg.Sources), Filters: len(cfg.Filters), Virtual: virtual, MQTTClients: len(cfg.MQTTClients),
		Credentials: "environment references or redacted placeholders only", ExternalData: "runtime connectors are not embedded",
	}, "", "  ")
	if err != nil {
		fail(w, http.StatusInternalServerError, "无法生成方案包清单")
		return
	}
	var output bytes.Buffer
	archive := zip.NewWriter(&output)
	for name, content := range map[string][]byte{"manifest.json": manifest, "gateway.template.yaml": data} {
		file, createErr := archive.Create(name)
		if createErr != nil {
			fail(w, http.StatusInternalServerError, "无法生成方案包")
			return
		}
		if _, writeErr := file.Write(content); writeErr != nil {
			fail(w, http.StatusInternalServerError, "无法写入方案包")
			return
		}
	}
	if err := archive.Close(); err != nil || output.Len() > maxBundleBytes {
		fail(w, http.StatusRequestEntityTooLarge, "方案包超过 8 MiB 上限")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=streambridge-solution.zip")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(output.Bytes())
}
