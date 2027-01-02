package editor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image"
	"io"
	"mime"
	"net/http"
	"slices"

	"streambridge/internal/app"
	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/virtualsource"
)

func requestProgramOperator(r *http.Request) (virtualsource.ProgramOperator, bool) {
	op := virtualsource.ProgramOperator{Credential: sha256.Sum256([]byte(r.Header.Get("Authorization")))}
	values := r.Header.Values("X-Program-Lease")
	if len(values) == 0 {
		return op, true
	}
	if len(values) != 1 || len(values[0]) == 0 || len(values[0]) > 128 {
		return virtualsource.ProgramOperator{}, false
	}
	op.LeaseToken = values[0]
	return op, true
}

func (s *Server) virtualProgramStatus(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if r.Method != http.MethodGet || len(query) != 1 || len(query["source"]) != 1 || query.Get("source") == "" {
		fail(w, http.StatusBadRequest, "请选择一个频道读取节目状态")
		return
	}
	op, ok := requestProgramOperator(r)
	if !ok {
		fail(w, http.StatusBadRequest, "请检查节目控制锁请求头")
		return
	}
	state, current := s.gateway.EditorProgramStatus(query.Get("source"), op)
	if current == nil {
		fail(w, http.StatusConflict, "频道尚未运行，请检查已应用的配置")
		return
	}
	respond(w, http.StatusOK, map[string]any{"state": state, "virtual_program": current})
}

func (s *Server) virtualProgram(w http.ResponseWriter, r *http.Request) {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || kind != "application/json" {
		fail(w, http.StatusForbidden, "节目控制仅接受同源 JSON 请求")
		return
	}
	var request struct {
		Source string `json:"source"`
		virtualsource.ProgramCommand
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || request.Source == "" {
		fail(w, http.StatusBadRequest, "请检查频道、节目操作和请求大小")
		return
	}
	op, ok := requestProgramOperator(r)
	if !ok {
		fail(w, http.StatusBadRequest, "请检查节目控制锁请求头")
		return
	}
	request.Operator = op
	if app.Lite || s.gateway == nil {
		fail(w, http.StatusConflict, "节目控制需要运行中的标准版网关")
		return
	}
	revision := r.Header.Get("X-Config-Revision")
	// A decoded emergency image can take substantially longer than a normal
	// control request. Do the bounded preflight outside the configuration lock.
	if request.Action == "backup" {
		cfg, err := s.readAppliedRevision(revision)
		if err != nil || cfg.Validate() != nil {
			s.programConfigConflict(w)
			return
		}
		if err := preflightProgramBackup(r.Context(), cfg, request.Source, request.BackupFile); err != nil {
			switch {
			case r.Context().Err() != nil:
			case errors.Is(err, assets.ErrReadBusy):
				w.Header().Set("Retry-After", "1")
				fail(w, http.StatusTooManyRequests, "正在检查另一张备用图，请稍后重试")
			default:
				fail(w, http.StatusUnprocessableEntity, "备用图必须是该频道已引用且可完整解码的图片")
			}
			return
		}
	}
	s.saveMu.Lock()
	cfg, err := s.readAppliedRevision(revision)
	if err != nil || cfg.Validate() != nil {
		s.saveMu.Unlock()
		s.programConfigConflict(w)
		return
	}
	if r.Context().Err() != nil {
		s.saveMu.Unlock()
		return
	}
	result, err := s.gateway.ControlEditorProgram(cfg, request.Source, request.ProgramCommand)
	s.saveMu.Unlock()
	w.Header().Set("X-Config-Revision", revision)
	switch err {
	case nil:
		respond(w, http.StatusOK, result)
	case app.ErrProgramRevision:
		programConflict(w, "program_config_conflict", "运行中的节目单与当前配置不一致，请核对并应用配置")
	case virtualsource.ErrProgramLocked:
		programConflict(w, "program_locked", "另一会话正在控制此频道")
	case virtualsource.ErrProgramLeaseLost:
		programConflict(w, "program_lease_lost", "节目控制锁已失效，请刷新频道状态")
	case virtualsource.ErrProgramConflict:
		programConflict(w, "program_control_conflict", "节目控制状态已变化，请刷新频道状态")
	case virtualsource.ErrProgramUnavailable:
		fail(w, http.StatusConflict, "频道尚未出画或当前状态无法执行此操作")
	default:
		fail(w, http.StatusUnprocessableEntity, "请检查节目序号、有效时段、播放频次、跳转位置或已配置的备用图")
	}
}

var emergencyImageDecode = make(chan struct{}, 1)

func preflightProgramBackup(ctx context.Context, cfg *config.Config, sourceID, file string) error {
	index := slices.IndexFunc(cfg.Sources, func(source config.Source) bool { return source.ID == sourceID })
	if index < 0 || cfg.Sources[index].VirtualSource == nil {
		return virtualsource.ErrProgramCommand
	}
	name, err := virtualsource.ProgramBackupFile(*cfg.Sources[index].VirtualSource, file)
	if err != nil {
		return err
	}
	select {
	case emergencyImageDecode <- struct{}{}:
		defer func() { <-emergencyImageDecode }()
	default:
		return assets.ErrReadBusy
	}
	catalog, err := assets.FromEnvironment()
	if err != nil {
		return err
	}
	defer catalog.Close()
	data, _, err := catalog.ReadImage(ctx, name)
	if err != nil {
		return err
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return assets.ErrInvalid
	}
	return ctx.Err()
}

func (s *Server) programConfigConflict(w http.ResponseWriter) {
	if _, actual, err := s.read(); err == nil {
		w.Header().Set("X-Config-Revision", actual)
	}
	programConflict(w, "program_config_conflict", "配置版本已变化或配置无效，请重新读取并核对节目单")
}

func programConflict(w http.ResponseWriter, code, message string) {
	respond(w, http.StatusConflict, map[string]string{"code": code, "error": message})
}

func (s *Server) virtualProgramPreview(w http.ResponseWriter, r *http.Request) {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || err != nil || kind != "application/json" {
		fail(w, http.StatusForbidden, "直播预备仅接受同源 JSON 请求")
		return
	}
	var request struct {
		Source string `json:"source"`
		Item   int    `json:"item_index"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF || request.Source == "" || request.Item < 1 {
		fail(w, http.StatusBadRequest, "请检查频道和直播节目序号")
		return
	}
	if app.Lite || s.gateway == nil {
		fail(w, http.StatusConflict, "直播预备需要运行中的标准版网关")
		return
	}
	s.saveMu.Lock()
	revision := r.Header.Get("X-Config-Revision")
	cfg, err := s.readAppliedRevision(revision)
	if err != nil || cfg.Validate() != nil {
		s.saveMu.Unlock()
		fail(w, http.StatusConflict, "配置版本已变化或配置无效，请重新读取并核对节目单")
		return
	}
	sub, channelContext, err := s.gateway.ReserveProgramPreview(cfg, request.Source, request.Item)
	s.saveMu.Unlock()
	w.Header().Set("X-Config-Revision", revision)
	switch err {
	case nil:
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		detach := context.AfterFunc(channelContext, cancel)
		defer detach()
		if channelContext.Err() != nil || ctx.Err() != nil {
			sub.Stop()
			fail(w, http.StatusConflict, "节目单已变化，请重新读取并预备")
			return
		}
		s.serveLiveMJPEG(w, r.WithContext(ctx), sub, true)
	case app.ErrProgramRevision:
		fail(w, http.StatusConflict, "运行中的节目单与当前配置不一致，请核对并应用配置")
	case virtualsource.ErrProgramUnavailable:
		fail(w, http.StatusConflict, "直播来源暂不可用或已达到会话上限")
	default:
		fail(w, http.StatusUnprocessableEntity, "请选择一项已启用的直播节目")
	}
}
