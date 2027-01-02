package editor

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
)

const maxBundleBytes = 8 << 20
const bundleFormat = "streambridge-solution-v1"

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
	if r.URL.Query().Get("version") == "2" {
		s.exportBundleV2(w, r)
		return
	}
	if r.Method != http.MethodGet {
		fail(w, http.StatusMethodNotAllowed, "请使用 GET")
		return
	}
	cfg, _, err := s.read()
	if err != nil {
		fail(w, http.StatusBadRequest, "当前配置不可读，请先修复配置")
		return
	}
	cfg.WorkflowSetFile = ""
	cfg.WorkflowSet = nil
	cfg.VariablePersistence = nil
	template(&cfg)
	data, err := yaml.Marshal(cfg)
	if err != nil || len(data) > maxConfigTemplateBytes {
		fail(w, http.StatusRequestEntityTooLarge, "脱敏配置超过方案包大小上限")
		return
	}
	virtual := 0
	for _, source := range cfg.Sources {
		virtual += len(source.VirtualChannels)
	}
	manifest, err := json.MarshalIndent(bundleManifest{
		Format: bundleFormat, Schema: cfg.SchemaVersion, Created: time.Now().UTC(),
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

func parseBundle(data []byte) (config.Config, error) {
	invalid := errors.New("方案包结构或版本无效")
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(archive.File) != 2 {
		return config.Config{}, invalid
	}
	entries := make(map[string][]byte, 2)
	for _, file := range archive.File {
		var limit int64
		switch file.Name {
		case "manifest.json":
			limit = 4096
		case "gateway.template.yaml":
			limit = maxConfigTemplateBytes
		default:
			return config.Config{}, invalid
		}
		if _, found := entries[file.Name]; found || !file.Mode().IsRegular() || file.UncompressedSize64 > uint64(limit) {
			return config.Config{}, invalid
		}
		reader, err := file.Open()
		if err != nil {
			return config.Config{}, invalid
		}
		content, err := io.ReadAll(io.LimitReader(reader, limit+1))
		reader.Close()
		if err != nil || int64(len(content)) > limit {
			return config.Config{}, invalid
		}
		entries[file.Name] = content
	}
	var manifest bundleManifest
	if json.Unmarshal(entries["manifest.json"], &manifest) != nil || manifest.Format != bundleFormat {
		return config.Config{}, invalid
	}
	cfg, err := parseImportedTemplate(entries["gateway.template.yaml"])
	if err != nil {
		return config.Config{}, err
	}
	if cfg.SchemaVersion != manifest.Schema {
		return config.Config{}, invalid
	}
	return cfg, nil
}
