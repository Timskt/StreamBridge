package editor

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/config"
)

const maxBundleBytes = 8 << 20
const maxBundleTemplateBytes = 2 << 20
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
	if err != nil || len(data) > maxBundleTemplateBytes {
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

func (s *Server) importBundle(w http.ResponseWriter, r *http.Request) {
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || contentType != "application/zip" {
		fail(w, http.StatusForbidden, "仅允许同源提交 ZIP 方案包")
		return
	}
	if !s.bundleMu.TryLock() {
		fail(w, http.StatusTooManyRequests, "已有方案包正在校验")
		return
	}
	defer s.bundleMu.Unlock()
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBundleBytes))
	if err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			fail(w, http.StatusRequestEntityTooLarge, "方案包超过 8 MiB 上限")
		} else {
			fail(w, http.StatusBadRequest, "无法读取方案包")
		}
		return
	}
	cfg, err := parseBundle(data)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	operation := r.URL.Query().Get("mode")
	if operation != "" && operation != "save" {
		fail(w, http.StatusBadRequest, "无效的导入操作")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, revision, err := s.read()
	if err != nil {
		fail(w, http.StatusBadRequest, "当前配置不可读，请先修复配置")
		return
	}
	if r.Header.Get("X-Config-Revision") != revision {
		fail(w, http.StatusConflict, "磁盘配置已更改，请重新加载")
		return
	}
	preview := previewConfig(current, cfg)
	if operation == "" {
		respond(w, http.StatusOK, preview)
		return
	}
	body, err := yaml.Marshal(cfg)
	if err != nil || len(body) > maxBundleTemplateBytes {
		fail(w, http.StatusUnprocessableEntity, "无法生成 YAML 配置")
		return
	}
	if err := s.save(body, revision); err != nil {
		if errors.Is(err, errConflict) {
			fail(w, http.StatusConflict, "磁盘配置已更改，请重新加载")
		} else {
			fail(w, http.StatusInternalServerError, "无法写入配置，请检查文件与目录权限")
		}
		return
	}
	respond(w, http.StatusOK, struct {
		document
		Preview configPreview `json:"preview"`
	}{document: mask(cfg, s.revision(body)), Preview: preview})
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
			limit = maxBundleTemplateBytes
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
	cfg, err := config.ParseTemplate(entries["gateway.template.yaml"])
	if err != nil || cfg.SchemaVersion != manifest.Schema {
		return config.Config{}, invalid
	}
	if err := validateEditorAddresses(cfg); err != nil || cfg.ValidateTemplate() != nil {
		return config.Config{}, errors.New("方案包配置未通过校验，请检查字段和设备配置")
	}
	before, err := yaml.Marshal(cfg)
	if err != nil {
		return config.Config{}, invalid
	}
	template(&cfg)
	after, err := yaml.Marshal(cfg)
	if err != nil || !bytes.Equal(before, after) {
		return config.Config{}, errors.New("方案包须使用脱敏模板和环境变量引用")
	}
	return cfg, nil
}
