package editor

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"gopkg.in/yaml.v3"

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

func (s *Server) remember(id string, raw []byte) {
	const budget = 4 << 20
	history := []configRevision{{id, time.Now(), raw}}
	remaining := budget - len(raw)
	for _, item := range s.history {
		if item.id == id {
			continue
		}
		if len(history) == 8 || len(item.raw) > remaining {
			break
		}
		history = append(history, item)
		remaining -= len(item.raw)
	}
	s.history = history
}

func (s *Server) listHistory(w http.ResponseWriter, current config.Config, revision string) {
	type entry struct {
		Revision string        `json:"revision"`
		Saved    time.Time     `json:"saved"`
		Diff     configPreview `json:"diff"`
	}
	s.historyMu.RLock()
	history := append([]configRevision(nil), s.history...)
	s.historyMu.RUnlock()
	records := make([]entry, 0, len(history))
	for _, item := range history {
		if item.id == revision {
			continue
		}
		var cfg config.Config
		if yaml.Unmarshal(item.raw, &cfg) != nil {
			continue
		}
		diff := previewConfig(current, cfg)
		diff.Valid = cfg.ValidateTemplate() == nil
		if len(diff.Changes) > 32 {
			diff.Changes = diff.Changes[:32]
		}
		records = append(records, entry{item.id, item.saved, diff})
	}
	respond(w, 200, map[string]any{"entries": records, "revision": revision})
}

func checkCandidate(raw []byte) bool {
	candidate, err := config.Parse(raw)
	return err == nil && candidate.Validate() == nil && app.CheckFeatures(candidate) == nil
}

func (s *Server) restoreRevision(w http.ResponseWriter, input document) {
	s.historyMu.RLock()
	index := slices.IndexFunc(s.history, func(item configRevision) bool { return item.id == input.Restore })
	if index < 0 {
		s.historyMu.RUnlock()
		fail(w, 404, "历史版本已不可用，请刷新列表")
		return
	}
	item := s.history[index]
	s.historyMu.RUnlock()
	var cfg config.Config
	if yaml.Unmarshal(item.raw, &cfg) != nil || cfg.ValidateTemplate() != nil || s.gateway != nil && !checkCandidate(item.raw) {
		fail(w, 422, "该版本未通过配置检查，请核对环境变量和素材")
		return
	}
	if err := s.save(item.raw, input.Revision); err != nil {
		if errors.Is(err, errConflict) {
			fail(w, 409, "磁盘配置已更改，请重新加载")
			return
		}
		fail(w, 500, "写入历史版本失败，请检查文件和目录权限")
		return
	}
	respond(w, 200, mask(cfg, item.id))
}
