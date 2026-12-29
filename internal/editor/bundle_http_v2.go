//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

type bundleV2Preview struct {
	configImportPreview
	Plan              string                     `json:"plan,omitempty"`
	WorkflowRevision  string                     `json:"workflow_revision"`
	AddedWorkflows    []string                   `json:"added_workflows"`
	ReusedWorkflows   []string                   `json:"reused_workflows"`
	WorkflowConflicts []string                   `json:"workflow_conflicts"`
	Media             []assets.PortableMediaPlan `json:"media"`
	Blocked           bool                       `json:"blocked"`
}

func (s *Server) exportBundleV2(w http.ResponseWriter, r *http.Request) {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || kind != "application/json" {
		fail(w, http.StatusForbidden, "仅允许同源提交方案包选项")
		return
	}
	if !s.lockBundleV2(w) {
		return
	}
	defer s.configImportMu.Unlock()
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	var options struct {
		Media []string `json:"media"`
	}
	if decoder.Decode(&options) != nil || decoder.Decode(new(any)) != io.EOF || len(options.Media) > bundleV2MediaCount {
		fail(w, http.StatusBadRequest, "请选择不超过 16 个图片或视频")
		return
	}
	cfg, _, err := s.read()
	if err != nil {
		fail(w, http.StatusBadRequest, "当前配置不可读")
		return
	}
	var catalog *assets.Catalog
	if len(options.Media) != 0 {
		seen := make(map[string]bool, len(options.Media))
		for _, name := range options.Media {
			if _, err := assets.PortableMediaName(name); err != nil || seen[strings.ToLower(name)] {
				fail(w, http.StatusBadRequest, "所选素材名无效或重复")
				return
			}
			seen[strings.ToLower(name)] = true
		}
		catalog, err = assets.FromEnvironment()
		if err != nil {
			bundleV2AssetFailure(w, err)
			return
		}
		defer catalog.Close()
	}
	s.workflowMu.Lock()
	state, err := s.graphStateLocked()
	s.workflowMu.Unlock()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
		return
	}
	for i := range cfg.Sources {
		cfg.Sources[i].ONVIF = config.ONVIFConfig{}
	}
	template(&cfg)
	configYAML, err := yaml.Marshal(cfg)
	if err != nil || len(configYAML) > maxConfigTemplateBytes {
		fail(w, http.StatusUnprocessableEntity, "无法生成脱敏配置")
		return
	}
	collection := workflowYAMLSet{Schema: workflowSetSchema, Graphs: make([]workflowGraphDefinition, 0, len(state.Current.Graphs))}
	for _, graph := range state.Current.Graphs {
		graph.Paused = true
		collection.Graphs = append(collection.Graphs, graph)
	}
	workflows, err := encodeWorkflowYAML(collection, workflowSetYAMLLimit)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, errBundleV2Workflow.Error())
		return
	}
	var draft solutionBundleV2
	for _, name := range options.Media {
		draft.Media = append(draft.Media, assets.PortableMedia{Name: name})
	}
	if err := readBundleV2Configuration(&draft, configYAML, []byte(workflows), cfg.SchemaVersion); err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	ctx, cancel := bundleV2Deadline(w, r)
	defer cancel()
	output, err := os.CreateTemp("", "streambridge-bundle-export-*.zip")
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "无法创建临时方案包")
		return
	}
	defer os.Remove(output.Name())
	defer output.Close()
	slices.Sort(options.Media)
	if err := writeBundleV2(ctx, output, cfg.SchemaVersion, draft.ConfigYAML, []byte(workflows), catalog, options.Media); err != nil {
		bundleV2AssetFailure(w, err)
		return
	}
	if _, err := output.Seek(0, io.SeekStart); err != nil {
		fail(w, http.StatusInternalServerError, "无法读取临时方案包")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename=streambridge-solution-v2.zip")
	if info, err := output.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	_, _ = io.Copy(w, output)
}

func (s *Server) importBundleV2(w http.ResponseWriter, r *http.Request) {
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || !sameOrigin(r) || kind != "application/zip" || r.Header.Get("Content-Encoding") != "" {
		fail(w, http.StatusForbidden, "仅允许同源上传 ZIP 方案包")
		return
	}
	mode := r.URL.Query().Get("mode")
	if mode != "preview" && mode != "save" {
		fail(w, http.StatusBadRequest, "请选择预检或保存")
		return
	}
	revision := r.Header.Get("X-Config-Revision")
	if len(revision) != 64 && revision != "new" || mode == "save" && len(r.Header.Get("X-Bundle-Plan")) != 64 {
		fail(w, http.StatusConflict, "请获取当前磁盘配置版本并重新预检")
		return
	}
	if r.ContentLength > bundleV2Limit {
		fail(w, http.StatusRequestEntityTooLarge, "方案包超过 69 MiB 上限")
		return
	}
	if !s.lockBundleV2(w) {
		return
	}
	defer s.configImportMu.Unlock()
	ctx, cancel := bundleV2Deadline(w, r)
	defer cancel()
	input, err := os.CreateTemp("", "streambridge-bundle-import-*.zip")
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "无法创建临时上传文件")
		return
	}
	defer os.Remove(input.Name())
	defer input.Close()
	hash := sha256.New()
	size, err := io.CopyBuffer(io.MultiWriter(input, hash), http.MaxBytesReader(w, r.Body, bundleV2Limit), make([]byte, 32<<10))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			fail(w, http.StatusRequestEntityTooLarge, "方案包超过 69 MiB 上限")
		} else {
			fail(w, http.StatusBadRequest, "无法读取方案包")
		}
		return
	}
	bundle, err := readBundleV2(input, size)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	var catalog *assets.Catalog
	if len(bundle.Media)+len(bundle.Dependencies) != 0 {
		catalog, err = assets.FromEnvironment()
		if err != nil {
			bundleV2AssetFailure(w, err)
			return
		}
		defer catalog.Close()
	}
	var stage *assets.PortableMediaStage
	if mode == "preview" {
		err = assets.VerifyPortableMedia(ctx, bundle.Media)
	} else if len(bundle.Media) != 0 {
		stage, err = catalog.StagePortableMedia(ctx, bundle.Media)
		if stage != nil {
			defer stage.Close()
		}
	}
	if err != nil {
		bundleV2AssetFailure(w, err)
		return
	}
	var plans []assets.PortableMediaPlan
	if catalog != nil {
		plans, err = catalog.PlanPortableMedia(ctx, bundle.Media, bundle.Dependencies)
		if err != nil {
			bundleV2AssetFailure(w, err)
			return
		}
	}
	s.finalizeBundleV2(w, r, ctx, bundle, catalog, stage, plans, revision, hex.EncodeToString(hash.Sum(nil)), mode == "save")
}

func bundleV2Deadline(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(120 * time.Second)
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline.Add(10 * time.Second))
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	return ctx, cancel
}

func (s *Server) lockBundleV2(w http.ResponseWriter) bool {
	if s.configImportMu.TryLock() {
		return true
	}
	fail(w, http.StatusTooManyRequests, "已有方案包或配置正在处理")
	return false
}

func bundleV2AssetFailure(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, assets.ErrTooLarge), errors.Is(err, assets.ErrQuota):
		fail(w, http.StatusRequestEntityTooLarge, "方案包素材超出单文件、总容量或素材目录上限")
	case errors.Is(err, assets.ErrNotConfigured), errors.Is(err, assets.ErrDirectory):
		fail(w, http.StatusConflict, "需要可用的受控素材目录。请检查 STREAMBRIDGE_ASSETS")
	case errors.Is(err, assets.ErrBusy), errors.Is(err, assets.ErrImportBusy):
		fail(w, http.StatusTooManyRequests, "素材正在检查或导入，请稍后重试")
	case errors.Is(err, assets.ErrProbeUnavailable):
		fail(w, http.StatusUnprocessableEntity, "视频素材需要可用的 ffprobe")
	case errors.Is(err, assets.ErrImportWrite):
		fail(w, http.StatusServiceUnavailable, "无法暂存素材，请检查目录权限与容量")
	default:
		fail(w, http.StatusUnprocessableEntity, "素材文件、格式、内容校验或读取失败")
	}
}
