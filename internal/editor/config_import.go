package editor

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"

	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

const maxConfigTemplateBytes = 2 << 20

type configImportPreview struct {
	configPreview
	Application string `json:"application,omitempty"`
}

func (s *Server) importConfig(w http.ResponseWriter, r *http.Request, bundle bool) {
	if bundle && r.URL.Query().Get("version") == "2" {
		s.importBundleV2(w, r)
		return
	}
	mediaType, label, limit, maxSize := "application/yaml", "YAML 脱敏模板", maxConfigTemplateBytes, "2 MiB"
	parse := parseImportedTemplate
	if bundle {
		mediaType, label, limit, maxSize = "application/zip", "ZIP 方案包", maxBundleBytes, "8 MiB"
		parse = parseBundle
	}
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || contentType != mediaType {
		fail(w, http.StatusForbidden, "仅允许同源提交"+label)
		return
	}
	operation := r.URL.Query().Get("mode")
	if operation != "" && operation != "save" {
		fail(w, http.StatusBadRequest, "无效的导入操作")
		return
	}
	expectedRevision := r.Header.Get("X-Config-Revision")
	if expectedRevision == "" {
		fail(w, http.StatusConflict, "缺少配置修订，请重新加载")
		return
	}
	if !s.configImportMu.TryLock() {
		fail(w, http.StatusTooManyRequests, "已有配置正在校验")
		return
	}
	defer s.configImportMu.Unlock()
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(limit)))
	if err != nil {
		var sizeErr *http.MaxBytesError
		if errors.As(err, &sizeErr) {
			fail(w, http.StatusRequestEntityTooLarge, label+"超过 "+maxSize+" 上限")
		} else {
			fail(w, http.StatusBadRequest, "无法读取"+label)
		}
		return
	}
	cfg, err := parse(data)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current, revision, err := s.read()
	if err != nil {
		fail(w, http.StatusBadRequest, "当前配置不可读，请先修复配置")
		return
	}
	if expectedRevision != revision {
		fail(w, http.StatusConflict, "磁盘配置已更改，请重新加载")
		return
	}
	cfg.AssetVersions = current.AssetVersions
	if bundle {
		cfg.WorkflowSetFile = current.WorkflowSetFile
		cfg.WorkflowSet = current.WorkflowSet
		cfg.VariablePersistence = current.VariablePersistence
		cfg.VariableNamespaces = current.VariableNamespaces
		if cfg.ValidateTemplate() != nil {
			fail(w, http.StatusUnprocessableEntity, "方案包与本机设置不兼容，请核对已声明的变量命名空间")
			return
		}
	} else if cfg.HasWorkflowDeployment() {
		if err := ValidateWorkflowDeployment(s.path, &cfg); err != nil {
			fail(w, http.StatusUnprocessableEntity, "工作流部署未通过校验，请检查 YAML 内容和目标私有部署目录")
			return
		}
	}
	if app.Lite && hasStandardVariables(cfg) {
		fail(w, http.StatusUnprocessableEntity, standardVariablesRequired)
		return
	}
	if s.gateway != nil && requiresStandard(&cfg) {
		fail(w, http.StatusUnprocessableEntity, standardTemplateRequired)
		return
	}
	// Save decoded configuration, excluding comments and fields outside the schema.
	data, err = yaml.Marshal(cfg)
	if err != nil || len(data) > maxConfigTemplateBytes {
		fail(w, http.StatusUnprocessableEntity, "无法生成 YAML 配置")
		return
	}
	preview := configImportPreview{configPreview: previewConfig(current, cfg)}
	if operation == "" {
		if !s.checkVariableNamespaces(w, cfg.VariableNamespaces) {
			return
		}
		if s.gateway != nil {
			preview.Application, preview.Restart = s.candidateApplication(data)
		}
		respond(w, http.StatusOK, preview)
		return
	}
	if err := s.applyVariableNamespaces(cfg.VariableNamespaces, data, revision); err != nil {
		if errors.Is(err, errNamespaceConflict) {
			fail(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errors.Is(err, errConflict) {
			fail(w, http.StatusConflict, "磁盘配置已更改，请重新加载")
		} else {
			fail(w, http.StatusInternalServerError, "无法写入配置，请检查文件与目录权限")
		}
		return
	}
	result := mask(cfg, s.revision(data))
	result.ActiveVariableNamespaces = s.availableScopes()
	result.Application, result.RestartRequired = s.configApplication(result.Revision)
	preview.Application = result.Application
	if s.gateway != nil {
		preview.Restart = result.RestartRequired
	}
	respond(w, http.StatusOK, struct {
		document
		Preview configImportPreview `json:"preview"`
	}{document: result, Preview: preview})
}

func parseImportedTemplate(data []byte) (config.Config, error) {
	cfg, err := config.ParseTemplate(data)
	if err != nil {
		return config.Config{}, errors.New("请检查 YAML 格式、版本及字段名，仅支持单份配置文档")
	}
	if len(cfg.AssetVersions) != 0 {
		return config.Config{}, errors.New("素材版本仅供本机回滚，请使用导出的脱敏模板导入")
	}
	if validateEditorAddresses(cfg) != nil || cfg.ValidateTemplate() != nil {
		return config.Config{}, errors.New("模板未通过校验，请检查字段和设备配置")
	}
	before, err := yaml.Marshal(cfg)
	if err != nil {
		return config.Config{}, errors.New("无法读取脱敏模板")
	}
	template(&cfg)
	after, err := yaml.Marshal(cfg)
	if err != nil || !bytes.Equal(before, after) {
		return config.Config{}, errors.New("请用脱敏模板和完整的环境变量引用替换配置中的地址、账号和凭据")
	}
	return cfg, nil
}
