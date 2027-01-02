package editor

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

// Keep pre-save YAML in memory only. Credentials may be literal values or
// references. Neither the original text nor resolved secrets go to the UI.
type configRevision struct {
	id    string
	saved time.Time
	raw   []byte
}

const historyWorkflowDeploymentIssue = "该版本的工作流部署文件未通过校验，请检查私有部署目录、YAML 内容与容量"
const historyInlineWorkflowIssue = "该版本的内联工作流未通过校验，请检查 YAML 内容与容量"

func (s *Server) remember(id string, raw []byte) {
	const budget = 4 << 20
	if id == "" || len(raw) == 0 || len(raw) > 2<<20 {
		return
	}
	history := []configRevision{{id, time.Now(), bytes.Clone(raw)}}
	remaining := budget - len(raw)
	for _, item := range s.history {
		if item.id == id {
			continue
		}
		if len(history) == 8 || len(item.raw) > remaining {
			break
		}
		history = append(history, configRevision{id: item.id, saved: item.saved, raw: bytes.Clone(item.raw)})
		remaining -= len(item.raw)
	}
	s.history = history
}

func (s *Server) listHistory(w http.ResponseWriter, current config.Config, revision string) {
	type entry struct {
		Revision string        `json:"revision"`
		Saved    time.Time     `json:"saved"`
		Diff     configPreview `json:"diff"`
		Issue    string        `json:"issue,omitempty"`
	}
	s.historyMu.RLock()
	history := append([]configRevision(nil), s.history...)
	s.historyMu.RUnlock()
	records := make([]entry, 0, len(history))
	checkedFiles := make(map[string]bool)
	for _, item := range history {
		if item.id == revision {
			continue
		}
		cfg, err := config.ParseTemplate(item.raw)
		if err != nil {
			continue
		}
		diff := previewConfig(current, cfg)
		diff.Valid = cfg.ValidateTemplate() == nil && (!app.Lite || !hasStandardVariables(cfg))
		var issue string
		if diff.RequiresStandard {
			diff.Valid = diff.Valid && s.gateway == nil
			issue = standardTemplateRequired
		}
		if diff.Valid && cfg.WorkflowSetFile != "" {
			key := cfg.WorkflowSetFile + "\x00" + strings.Join(cfg.VariableNamespaces, "\x00")
			valid, checked := checkedFiles[key]
			if !checked {
				valid = ValidateWorkflowDeployment(s.path, &cfg) == nil
				checkedFiles[key] = valid
			}
			if !valid {
				diff.Valid = false
				issue = historyWorkflowDeploymentIssue
			}
		}
		if diff.Valid && cfg.WorkflowSet != nil && ValidateWorkflowDeployment(s.path, &cfg) != nil {
			diff.Valid = false
			issue = historyInlineWorkflowIssue
		}
		if diff.Valid {
			if err := s.applyVariableNamespaces(cfg.VariableNamespaces, nil, ""); err != nil {
				diff.Valid = false
				issue = err.Error()
			}
		}
		if len(diff.Changes) > 32 {
			diff.Changes = diff.Changes[:32]
		}
		records = append(records, entry{item.id, item.saved, diff, issue})
	}
	respond(w, 200, map[string]any{"entries": records, "revision": revision})
}

func checkCandidate(raw []byte) bool {
	candidate, err := config.Parse(raw)
	return err == nil && candidate.Validate() == nil && app.CheckFeatures(candidate) == nil
}

func (s *Server) checkHistoryCandidate(raw []byte) (config.Config, string) {
	cfg, err := config.ParseTemplate(raw)
	if err != nil || cfg.ValidateTemplate() != nil || s.gateway != nil && !checkCandidate(raw) {
		return config.Config{}, "该版本未通过配置检查，请核对环境变量和素材"
	}
	if app.Lite && hasStandardVariables(cfg) {
		return config.Config{}, standardVariablesRequired
	}
	if err := ValidateWorkflowDeployment(s.path, &cfg); err != nil {
		if cfg.WorkflowSet != nil {
			return config.Config{}, historyInlineWorkflowIssue
		}
		return config.Config{}, historyWorkflowDeploymentIssue
	}
	return cfg, ""
}

func (s *Server) restoreRevision(w http.ResponseWriter, input document) {
	item, ok := s.historyRevision(input.Restore)
	if !ok {
		fail(w, 404, "历史版本已不可用，请刷新列表")
		return
	}
	cfg, issue := s.checkHistoryCandidate(item.raw)
	if issue != "" {
		fail(w, http.StatusUnprocessableEntity, issue)
		return
	}
	if err := s.applyVariableNamespaces(cfg.VariableNamespaces, item.raw, input.Revision); err != nil {
		if errors.Is(err, errNamespaceConflict) {
			fail(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errors.Is(err, errConflict) {
			fail(w, 409, "磁盘配置已更改，请重新加载")
			return
		}
		fail(w, 500, "写入历史版本失败，请检查文件和目录权限")
		return
	}
	result := mask(cfg, item.id)
	result.ActiveVariableNamespaces = s.availableScopes()
	result.Application, result.RestartRequired = s.configApplication(result.Revision)
	respond(w, http.StatusOK, result)
}

func (s *Server) historyRevision(id string) (configRevision, bool) {
	s.historyMu.RLock()
	defer s.historyMu.RUnlock()
	index := slices.IndexFunc(s.history, func(item configRevision) bool { return item.id == id })
	if index < 0 {
		return configRevision{}, false
	}
	item := s.history[index]
	item.raw = bytes.Clone(item.raw)
	return item, true
}

// rollbackRevision validates the preserved YAML template, atomically saves it,
// and then applies it through the same Gateway.Reload transaction used by the
// file watcher. Environment references and comments remain byte-for-byte intact.
func (s *Server) rollbackRevision(w http.ResponseWriter, input document) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, revision, err := s.read()
	if err != nil {
		fail(w, http.StatusBadRequest, "当前配置不可读，请检查 YAML 文件")
		return
	}
	if revision != input.Revision {
		fail(w, http.StatusConflict, "磁盘配置已更改，请重新加载")
		return
	}
	item, ok := s.historyRevision(input.Restore)
	if !ok {
		fail(w, http.StatusNotFound, "历史版本已不可用，请刷新列表")
		return
	}
	previous, issue := s.checkHistoryCandidate(item.raw)
	if issue != "" {
		fail(w, http.StatusUnprocessableEntity, issue)
		return
	}
	var oldRaw []byte
	oldExists := revision != "new"
	if oldExists {
		oldRaw, err = os.ReadFile(s.path)
		if err != nil || s.revision(oldRaw) != revision {
			fail(w, http.StatusConflict, "磁盘配置已更改，请重新加载")
			return
		}
	}
	if err := s.applyVariableNamespaces(previous.VariableNamespaces, item.raw, revision); err != nil {
		if errors.Is(err, errNamespaceConflict) {
			fail(w, http.StatusUnprocessableEntity, err.Error())
			return
		}
		if errors.Is(err, errConflict) {
			fail(w, http.StatusConflict, "磁盘配置已更改，请重新加载")
			return
		}
		fail(w, http.StatusInternalServerError, "回滚配置写入失败，请检查文件与目录权限")
		return
	}
	newRevision := s.revision(item.raw)
	applied := false
	restartRequired := false
	if s.gateway != nil && !slices.Equal(s.availableScopes(), previous.VariableNamespaces) {
		restartRequired = true
	} else if s.gateway != nil {
		if err := s.gateway.Reload(item.raw); err != nil {
			if errors.Is(err, app.ErrRestart) {
				restartRequired = true
			} else {
				if restoreErr := s.restoreDiskAfterFailedRollback(oldRaw, oldExists, newRevision); restoreErr != nil {
					fail(w, http.StatusInternalServerError, "运行时应用失败，磁盘恢复也未完成，请立即检查配置")
					return
				}
				fail(w, http.StatusUnprocessableEntity, "运行时应用失败，已恢复原磁盘配置，网关继续使用原配置")
				return
			}
		} else {
			if !app.Lite {
				s.syncVariableOverlays()
			}
			if err := s.syncWorkflowDeployment(); err != nil {
				fail(w, http.StatusUnprocessableEntity, "配置已保存并回滚，工作流沿用上次发布版本。请检查配置目录权限后再次应用。")
				return
			}
			applied = true
		}
	}
	respond(w, http.StatusOK, map[string]any{
		"config":                     mask(previous, newRevision).Config,
		"active_variable_namespaces": s.availableScopes(),
		"revision":                   newRevision,
		"saved":                      true,
		"applied":                    applied,
		"requires_standard":          requiresStandard(&previous),
		"restart_required":           restartRequired,
	})
}

func (s *Server) restoreDiskAfterFailedRollback(previous []byte, existed bool, failedRevision string) error {
	if existed {
		return s.save(previous, failedRevision)
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	_, current, err := s.read()
	if err != nil {
		return err
	}
	if current != failedRevision {
		return errConflict
	}
	return os.Remove(s.path)
}
