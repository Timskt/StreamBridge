package editor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

type assetCatalogView struct {
	Enabled             bool              `json:"enabled"`
	Available           bool              `json:"available"`
	ReadOnly            bool              `json:"read_only"`
	ImportEnabled       bool              `json:"import_enabled"`
	VideoProbeAvailable bool              `json:"video_probe_available"`
	Reason              string            `json:"reason,omitempty"`
	Limits              assets.Limits     `json:"limits"`
	Items               []assets.Metadata `json:"items"`
	Truncated           bool              `json:"truncated"`
	Usage               *assets.Usage     `json:"usage,omitempty"`
	References          *assetReferences  `json:"references,omitempty"`
}

type assetReferences struct {
	Complete bool                          `json:"complete"`
	Files    map[string]*assetReferenceSet `json:"files"`
}

type assetReferenceSet struct {
	Count     int              `json:"count"`
	Items     []assetReference `json:"items"`
	Version   bool             `json:"version,omitempty"`
	Protected bool             `json:"protected,omitempty"`
	Active    bool             `json:"active,omitempty"`
}

type assetReference struct {
	Stage      string `json:"stage"`
	Kind       string `json:"kind"`
	Source     string `json:"source,omitempty"`
	ItemIndex  int    `json:"item_index,omitempty"`
	Filter     string `json:"filter,omitempty"`
	Scene      string `json:"scene,omitempty"`
	SceneIndex int    `json:"scene_index"`
	LayerIndex int    `json:"layer_index"`
	Field      string `json:"field"`
}

const maxAssetReferenceDetails = 24

func (s *Server) catalogAssetReferences(items []assets.Metadata) *assetReferences {
	references := &assetReferences{Files: make(map[string]*assetReferenceSet)}
	visible := make(map[string]*assetReferenceSet, len(items))
	for _, item := range items {
		name := strings.ToLower(item.File)
		if visible[name] == nil {
			visible[name] = &assetReferenceSet{}
		}
	}
	s.mu.Lock()
	saved, _, err := s.read()
	running, applied := s.gateway.ConfigSnapshot()
	s.mu.Unlock()
	references.Complete = err == nil
	if err == nil {
		collectAssetReferences(visible, &saved, "saved")
	}
	if applied {
		collectAssetReferences(visible, &running, "running")
		for _, file := range s.gateway.ActiveAssetFiles() {
			if entry := visible[strings.ToLower(file)]; entry != nil {
				entry.Active = true
			}
		}
	}
	for name, entry := range visible {
		if entry.Count != 0 || entry.Protected || entry.Active {
			references.Files[name] = entry
		}
	}
	return references
}

func collectAssetReferences(files map[string]*assetReferenceSet, cfg *config.Config, stage string) {
	for _, family := range cfg.AssetVersions {
		if entry := files[strings.ToLower(family.Current.File)]; entry != nil {
			entry.Protected = true
			if stage == "saved" {
				entry.Version = true
			}
		}
		for _, v := range family.Previous {
			if entry := files[strings.ToLower(v.File)]; entry != nil {
				entry.Protected = true
			}
		}
	}
	walkAssetReferences(cfg, func(file *string, reference assetReference, _ string) {
		entry := files[strings.ToLower(*file)]
		if entry == nil {
			return
		}
		entry.Count++
		if len(entry.Items) < maxAssetReferenceDetails {
			reference.Stage = stage
			entry.Items = append(entry.Items, reference)
		}
	})
}

// Visitors mutate fields only on private YAML templates, never on the running snapshot.
func walkAssetReferences(cfg *config.Config, add func(*string, assetReference, string)) {
	add(&cfg.Branding.LogoFile, assetReference{Kind: "branding", Field: "logo_file"}, "")
	add(&cfg.Branding.LoginLogoFile, assetReference{Kind: "branding", Field: "login_logo_file"}, "")
	for _, source := range cfg.Sources {
		channel := source.VirtualSource
		if channel == nil {
			continue
		}
		ref := assetReference{Kind: "virtual_source", Source: assetReferenceID(source.ID), Field: "file"}
		add(&channel.File, ref, "")
		ref.Field = "end_file"
		add(&channel.EndFile, ref, "")
		ref.Field = "backup_file"
		add(&channel.BackupFile, ref, "")
		ref.Field = "playlist"
		for i := range channel.Playlist {
			if channel.Playlist[i].File == "" {
				continue
			}
			ref.ItemIndex = i
			add(&channel.Playlist[i].File, ref, "")
		}
	}
	for _, filter := range cfg.Filters {
		if filter.Enhancement != nil {
			add(&filter.Enhancement.ReferenceFile, assetReference{Kind: "enhancement", Filter: assetReferenceID(filter.ID), Field: "reference_file"}, "")
		}
		addLayers := func(layers []config.FilterLayer, reference assetReference, sceneAudio string) {
			reference.Filter = assetReferenceID(filter.ID)
			for index := range layers {
				layer := &layers[index]
				audio := sceneAudio
				if audio == "" && !filter.Mute {
					audio = layer.Audio
				}
				reference.LayerIndex = index
				reference.Field = "file"
				add(&layer.File, reference, audio)
				reference.Field = "font"
				add(&layer.Font, reference, "")
			}
		}
		addLayers(filter.Layers, assetReference{Kind: "filter"}, "")
		for index, scene := range filter.Scenes {
			addLayers(scene.Layers, assetReference{Kind: "schedule", SceneIndex: index}, "")
		}
		for index, scene := range filter.DirectorScenes {
			addLayers(scene.Layers, assetReference{Kind: "director", Scene: assetReferenceID(scene.ID), SceneIndex: index}, scene.Audio)
		}
	}
}

// Saved configuration can be edited outside the workbench. Only expose
// identifiers that can be used for navigation, never arbitrary field text.
func assetReferenceID(id string) string {
	if len(id) > 128 {
		return ""
	}
	for _, character := range id {
		if character != '-' && character != '_' && character != '.' &&
			(character < '0' || character > '9') && (character < 'A' || character > 'Z') && (character < 'a' || character > 'z') {
			return ""
		}
	}
	return id
}

func (s *Server) assets(w http.ResponseWriter, r *http.Request) {
	wanted := http.MethodGet
	if r.URL.Path == "/api/assets/probe" || r.URL.Path == "/api/assets/import" || r.URL.Path == "/api/assets/delete" {
		wanted = http.MethodPost
	}
	if r.Method != wanted && !(r.URL.Path == "/api/assets/content" && r.Method == http.MethodHead) {
		w.Header().Set("Allow", wanted)
		if r.URL.Path == "/api/assets/content" {
			w.Header().Set("Allow", "GET, HEAD")
		}
		fail(w, http.StatusMethodNotAllowed, "请使用素材接口支持的请求方式")
		return
	}
	if !assets.Enabled {
		assetFailure(w, assets.Metadata{}, assets.ErrDisabled)
		return
	}
	var command struct {
		File     string `json:"file"`
		Optimize bool   `json:"optimize,omitempty"`
	}
	if r.URL.Path == "/api/assets/probe" {
		kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if !sameOrigin(r) || err != nil || kind != "application/json" {
			fail(w, http.StatusForbidden, "仅允许同源 JSON 素材检查")
			return
		}
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF {
			fail(w, http.StatusBadRequest, "请检查素材文件名和请求大小")
			return
		}
	}
	if r.URL.Path == "/api/assets/import" {
		s.importAsset(w, r)
		return
	}
	if r.URL.Path == "/api/assets/delete" {
		s.deleteAsset(w, r)
		return
	}
	catalog, err := assets.FromEnvironment()
	if r.URL.Path == "/api/assets" && errors.Is(err, assets.ErrNotConfigured) {
		respond(w, http.StatusOK, assetCatalogView{
			Enabled: true, ReadOnly: true, ImportEnabled: false, Reason: "directory_not_configured",
			Limits: assets.DefaultLimits(), Items: []assets.Metadata{},
		})
		return
	}
	if err != nil {
		assetFailure(w, assets.Metadata{}, err)
		return
	}
	defer catalog.Close()
	if r.URL.Path == "/api/assets/content" {
		s.assetContent(w, r, catalog)
		return
	}
	if wanted == http.MethodGet {
		inventory, err := catalog.List(r.Context())
		if err != nil {
			assetFailure(w, assets.Metadata{}, err)
			return
		}
		result := assetCatalogView{
			Enabled: true, Available: true, ReadOnly: true, ImportEnabled: true, VideoProbeAvailable: assets.ProbeAvailable(),
			Limits: assets.DefaultLimits(), Items: inventory.Items, Truncated: inventory.Truncated,
		}
		if r.URL.Query().Get("references") == "1" {
			usage := catalog.Usage(r.Context())
			result.Usage = &usage
			result.References = s.catalogAssetReferences(inventory.Items)
		}
		respond(w, http.StatusOK, result)
		return
	}
	item, err := catalog.Probe(r.Context(), command.File)
	if err != nil {
		assetFailure(w, item, err)
		return
	}
	result := map[string]any{"asset": item, "read_only": true}
	if command.Optimize {
		result["optimization"] = assetOptimizationPlan(item)
	}
	respond(w, http.StatusOK, result)
}

func (s *Server) deleteAsset(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		fail(w, http.StatusForbidden, "仅允许同源素材删除请求")
		return
	}
	if r.ContentLength != 0 {
		fail(w, http.StatusBadRequest, "素材删除请求不能携带正文")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	name := r.URL.Query().Get("file")
	current, _, err := s.read()
	if err != nil {
		fail(w, http.StatusConflict, "无法读取当前配置，素材删除已拒绝")
		return
	}
	if current.ReferencesAsset(name) {
		assetFailure(w, assets.Metadata{File: name}, assets.ErrInUse)
		return
	}
	catalog, err := assets.FromEnvironment()
	if err != nil {
		assetFailure(w, assets.Metadata{File: name}, err)
		return
	}
	defer catalog.Close()
	remove := func() error { return catalog.Remove(name) }
	if s.gateway != nil {
		unused, err := s.gateway.RemoveAssetIfUnused(name, remove)
		if err != nil {
			assetFailure(w, assets.Metadata{File: name}, err)
			return
		}
		if !unused {
			assetFailure(w, assets.Metadata{File: name}, assets.ErrInUse)
			return
		}
	} else if err := remove(); err != nil {
		assetFailure(w, assets.Metadata{File: name}, err)
		return
	}
	respond(w, http.StatusOK, map[string]any{"deleted": true, "file": name})
}

func (s *Server) importAsset(w http.ResponseWriter, r *http.Request) {
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !sameOrigin(r) || err != nil || kind != "application/octet-stream" || r.Header.Get("Content-Encoding") != "" {
		fail(w, http.StatusForbidden, "请从同源页面直接提交 application/octet-stream 素材内容")
		return
	}
	name := r.URL.Query().Get("file")
	limit, err := assets.ImportLimit(name)
	if err != nil {
		assetFailure(w, assets.Metadata{}, err)
		return
	}
	if r.ContentLength > limit {
		assetFailure(w, assets.Metadata{}, assets.ErrTooLarge)
		return
	}
	catalog, err := assets.FromEnvironment()
	if err != nil {
		assetFailure(w, assets.Metadata{}, err)
		return
	}
	defer catalog.Close()
	controller := http.NewResponseController(w)
	deadline := time.Now().Add(time.Duration(assets.ImportTimeoutSeconds) * time.Second)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline.Add(10 * time.Second))
	r.Body = http.MaxBytesReader(w, r.Body, limit+1)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		_ = controller.SetReadDeadline(time.Now())
		_ = r.Body.Close()
	})
	defer stop()
	item, err := catalog.Import(ctx, name, r.Body)
	if err != nil {
		var bodyTooLarge *http.MaxBytesError
		if errors.As(err, &bodyTooLarge) {
			assetFailure(w, item, assets.ErrTooLarge)
			return
		}
		assetFailure(w, item, err)
		return
	}
	respond(w, http.StatusCreated, map[string]any{"asset": item, "imported": true})
}

func (s *Server) assetContent(w http.ResponseWriter, r *http.Request, catalog *assets.Catalog) {
	name := r.URL.Query().Get("file")
	extension := strings.ToLower(filepath.Ext(name))
	if extension == ".png" || extension == ".jpg" || extension == ".jpeg" {
		data, item, err := catalog.ReadImage(r.Context(), name)
		if err != nil {
			assetFailure(w, item, err)
			return
		}
		w.Header().Set("Content-Type", item.MediaType)
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("Content-Disposition", "inline; filename=\""+item.File+"\"")
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(assets.ContentTimeoutSeconds)*time.Second)
	defer cancel()
	controller := http.NewResponseController(w)
	_ = controller.SetWriteDeadline(time.Now().Add(time.Duration(assets.ContentTimeoutSeconds) * time.Second))
	handle, err := catalog.OpenVideo(ctx, name)
	if err != nil {
		assetFailure(w, assets.Metadata{}, err)
		return
	}
	defer handle.Close()
	if strings.Contains(r.Header.Get("Range"), ",") {
		w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(handle.Metadata.SizeBytes, 10))
		fail(w, http.StatusRequestedRangeNotSatisfiable, "素材预览每次只支持一个字节范围")
		return
	}
	if !rangeWithinBudget(r.Header.Get("Range"), handle.Metadata.SizeBytes) {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", handle.Metadata.SizeBytes))
		fail(w, http.StatusRequestedRangeNotSatisfiable, "素材范围超出文件或单次预览预算")
		return
	}
	w.Header().Set("Content-Type", handle.Metadata.MediaType)
	w.Header().Set("Content-Disposition", "inline; filename=\""+handle.Metadata.File+"\"")
	w.Header().Set("Accept-Ranges", "bytes")
	reader := &assetVideoReader{ctx: ctx, section: io.NewSectionReader(handle.File, 0, handle.Metadata.SizeBytes)}
	http.ServeContent(w, r, handle.Metadata.File, time.Time{}, reader)
}

func rangeWithinBudget(value string, size int64) bool {
	if value == "" {
		return true
	}
	if len(value) < len("bytes=") || !strings.EqualFold(value[:len("bytes=")], "bytes=") {
		return false
	}
	parts := strings.Split(value[len("bytes="):], "-")
	if len(parts) != 2 {
		return false
	}
	if parts[0] == "" {
		suffix, err := strconv.ParseInt(parts[1], 10, 64)
		return err == nil && suffix > 0 && size > 0 && min(suffix, size) <= assets.MaxVideoBytes
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 || start >= size {
		return false
	}
	end := size - 1
	if parts[1] != "" {
		end, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil || end < start {
			return false
		}
		end = min(end, size-1)
	}
	return end-start+1 <= assets.MaxVideoBytes
}

type assetVideoReader struct {
	ctx     context.Context
	section *io.SectionReader
}

func (r *assetVideoReader) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.section.Read(data)
}

func (r *assetVideoReader) Seek(offset int64, whence int) (int64, error) {
	return r.section.Seek(offset, whence)
}

func assetFailure(w http.ResponseWriter, item assets.Metadata, err error) {
	status, code, message := http.StatusUnprocessableEntity, "invalid_media", "素材内容或媒体属性未通过校验"
	switch {
	case errors.Is(err, assets.ErrDisabled):
		status, code, message = http.StatusNotImplemented, "standard_required", "素材目录需要标准版"
	case errors.Is(err, assets.ErrNotConfigured):
		status, code, message = http.StatusConflict, "directory_not_configured", "请通过 STREAMBRIDGE_ASSETS 配置本地素材目录"
	case errors.Is(err, assets.ErrDirectory):
		status, code, message = http.StatusConflict, "directory_unavailable", "本地素材目录不可用，请检查服务配置和读取权限"
	case errors.Is(err, assets.ErrName):
		status, code, message = http.StatusBadRequest, "invalid_filename", "素材需要目录内的普通文件名，长度最多 128 字节"
	case errors.Is(err, assets.ErrType):
		status, code, message = http.StatusUnprocessableEntity, "unsupported_type", "素材支持 PNG/JPEG、MP4/MKV/TS、UTF-8 文本、JSON 对象和 TTF/TTC/OTF 字体"
	case errors.Is(err, assets.ErrNotFound):
		status, code, message = http.StatusNotFound, "not_found", "素材文件不存在"
	case errors.Is(err, assets.ErrNotRegular):
		code, message = "not_regular", "素材需要可读取的普通文件，请检查符号链接和权限"
	case errors.Is(err, assets.ErrChanged):
		status, code, message = http.StatusConflict, "changed_during_probe", "素材在检查中发生变化，请完成写入后重试"
	case errors.Is(err, assets.ErrBusy):
		status, code, message = http.StatusTooManyRequests, "probe_busy", "另一素材正在检查，请稍后重试"
		w.Header().Set("Retry-After", "1")
	case errors.Is(err, assets.ErrImportBusy):
		status, code, message = http.StatusTooManyRequests, "import_busy", "另一素材正在导入，请稍后重试"
		w.Header().Set("Retry-After", "1")
	case errors.Is(err, assets.ErrReadBusy):
		status, code, message = http.StatusTooManyRequests, "content_busy", "素材预览已达到并发上限，请稍后重试"
		w.Header().Set("Retry-After", "1")
	case errors.Is(err, assets.ErrExists):
		status, code, message = http.StatusConflict, "filename_exists", "素材文件名已存在，请使用新文件名"
	case errors.Is(err, assets.ErrTooLarge):
		status, code, message = http.StatusRequestEntityTooLarge, "file_too_large", "素材超过该类型的文件大小上限"
	case errors.Is(err, assets.ErrQuota):
		status, code, message = http.StatusInsufficientStorage, "directory_capacity", "素材目录已达到文件数量或总字节预算"
	case errors.Is(err, assets.ErrImportRead):
		status, code, message = http.StatusBadRequest, "import_incomplete", "未能完整读取素材，请重新选择文件导入"
	case errors.Is(err, assets.ErrImportWrite):
		status, code, message = http.StatusConflict, "import_write_failed", "无法写入素材目录，请检查权限和可用空间"
	case errors.Is(err, assets.ErrImportPublish):
		status, code, message = http.StatusConflict, "import_publish_failed", "无法原子发布素材，请检查目录写入权限及文件系统硬链接支持"
	case errors.Is(err, assets.ErrInUse):
		status, code, message = http.StatusConflict, "asset_in_use", "素材仍被配置、版本历史或在播任务使用，请先解除引用并等待任务结束"
	case errors.Is(err, assets.ErrVerifiedCleanup):
		status, code, message = http.StatusConflict, "verified_cleanup_required", "此文件使用优化副本命名，请在素材库打开「副本清理」并预检。"
	case errors.Is(err, assets.ErrProbeUnavailable):
		status, code, message = http.StatusServiceUnavailable, "probe_unavailable", "本地 ffprobe 不可用，请安装或配置绝对路径 STREAMBRIDGE_FFPROBE"
	case errors.Is(err, assets.ErrProbeTimeout):
		status, code, message = http.StatusGatewayTimeout, "probe_timeout", "素材检查超过时间预算"
	case errors.Is(err, assets.ErrProbeFailed):
		code, message = "probe_failed", "本地 ffprobe 未能完成素材检查，请检查格式与工具版本"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		status, code, message = http.StatusRequestTimeout, "request_canceled", "素材检查请求已结束"
	}
	response := map[string]any{"error": message, "code": code}
	if item.File != "" {
		response["asset"] = item
	}
	respond(w, status, response)
}
