//go:build !lite && !liteweb

package editor

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/virtualsource"
)

// Unlike the compact catalog details, this list must never be truncated.
// Every index is local to exactly one immutable YAML revision and filename.
const maxReplacementReferences = 1024

type assetReplacementRequest struct {
	Action      string `json:"action"`
	Revision    string `json:"revision"`
	File        string `json:"file"`
	Mode        string `json:"mode,omitempty"`
	Replacement string `json:"replacement,omitempty"`
	Selected    []int  `json:"selected,omitempty"`
	Plan        string `json:"plan,omitempty"`
}

type assetVersionView struct {
	File   string `json:"file"`
	Active bool   `json:"active"`
}

type assetReplacementView struct {
	ID         string             `json:"id"`
	Tracked    bool               `json:"tracked"`
	References []assetReference   `json:"references"`
	Previous   []assetVersionView `json:"previous"`
	RetainedBy []string           `json:"retained_by,omitempty"`
	Active     bool               `json:"active"`
	Limit      int                `json:"limit"`
}

type assetReplacementRef struct {
	reference assetReference
	field     *string
	audio     string
}

func replacementReferences(cfg *config.Config, name string) []assetReplacementRef {
	var refs []assetReplacementRef
	walkAssetReferences(cfg, func(file *string, ref assetReference, audio string) {
		if strings.EqualFold(*file, name) && len(refs) <= maxReplacementReferences {
			ref.Stage = "saved"
			refs = append(refs, assetReplacementRef{ref, file, audio})
		}
	})
	return refs
}

func currentFamily(cfg *config.Config, name string) int {
	return slices.IndexFunc(cfg.AssetVersions, func(f config.AssetFamily) bool { return strings.EqualFold(f.Current.File, name) })
}

func (s *Server) inspectAssetFamily(cfg *config.Config, name string, refs []assetReplacementRef) assetReplacementView {
	active := make(map[string]bool)
	if s.gateway != nil {
		for _, file := range s.gateway.ActiveAssetFiles() {
			active[strings.ToLower(file)] = true
		}
	}
	view := assetReplacementView{ID: cfg.AssetVersionFamily(name), References: make([]assetReference, 0, len(refs)), Previous: []assetVersionView{}, Limit: config.MaxAssetPreviousVersions, Active: active[strings.ToLower(name)]}
	for _, ref := range refs {
		view.References = append(view.References, ref.reference)
	}
	for _, family := range cfg.AssetVersions {
		current := strings.EqualFold(family.Current.File, name)
		view.Tracked = view.Tracked || current
		for _, version := range family.Previous {
			if current {
				view.Previous = append(view.Previous, assetVersionView{version.File, active[strings.ToLower(version.File)]})
			} else if strings.EqualFold(version.File, name) {
				view.RetainedBy = append(view.RetainedBy, family.Current.File)
			}
		}
	}
	return view
}

func (input assetReplacementRequest) valid() bool {
	if _, err := assets.PortableMediaName(input.File); err != nil || len(input.Revision) != 64 {
		return false
	}
	if input.Action == "inspect" {
		return input.Mode == "" && input.Replacement == "" && len(input.Selected) == 0 && input.Plan == ""
	}
	if !(input.Action == "preview" && input.Plan == "" || input.Action == "save" && len(input.Plan) == 64) {
		return false
	}
	if _, err := assets.PortableMediaName(input.Replacement); err != nil {
		return false
	}
	if input.Mode != "release" && strings.EqualFold(input.File, input.Replacement) {
		return false
	}
	switch input.Mode {
	case "all", "rollback", "release":
		return len(input.Selected) == 0
	case "selected":
		return len(input.Selected) > 0 && len(input.Selected) <= maxReplacementReferences
	default:
		return false
	}
}

func (input assetReplacementRequest) choose(refs []assetReplacementRef) ([]assetReplacementRef, error) {
	if input.Mode == "release" {
		return nil, nil
	}
	if len(refs) == 0 {
		return nil, errors.New("该文件没有已保存的引用")
	}
	if input.Mode != "selected" {
		return refs, nil
	}
	if len(input.Selected) >= len(refs) {
		return nil, errors.New("请选择部分引用，或改用替换全部引用")
	}
	chosen := make([]assetReplacementRef, 0, len(input.Selected))
	seen := make([]bool, len(refs))
	for _, i := range input.Selected {
		if i < 0 || i >= len(refs) || seen[i] {
			return nil, errors.New("引用不存在或重复，请重新读取引用位置")
		}
		seen[i] = true
		chosen = append(chosen, refs[i])
	}
	return chosen, nil
}

func (input assetReplacementRequest) release(cfg *config.Config, refs []assetReplacementRef, active []string) error {
	for _, file := range active {
		if strings.EqualFold(file, input.Replacement) {
			return errors.New("该版本仍在运行，请等待任务结束后刷新")
		}
	}
	i := currentFamily(cfg, input.File)
	if i < 0 {
		return errors.New("该文件没有版本记录")
	}
	family := &cfg.AssetVersions[i]
	if input.Replacement == family.Current.File {
		if len(refs) > 0 || len(family.Previous) > 0 {
			return errors.New("请先解除当前文件的配置引用和全部历史版本保护")
		}
		cfg.AssetVersions = slices.Delete(cfg.AssetVersions, i, i+1)
		return nil
	}
	index := slices.IndexFunc(family.Previous, func(v config.AssetVersion) bool { return v.File == input.Replacement })
	if index < 0 {
		return errors.New("版本记录已变更，请重新读取")
	}
	family.Previous = slices.Delete(family.Previous, index, index+1)
	return nil
}

// Replacement never overwrites a file. Previous paths remain usable by an
// already playing clip, by the rollback window and by other selective forks.
func (input assetReplacementRequest) switchVersion(cfg *config.Config, refs []assetReplacementRef, old, next config.AssetVersion, meta assets.Metadata) error {
	for _, ref := range refs {
		if (ref.audio == "asset" || ref.audio == "mix") && len(meta.Audio) == 0 {
			return errors.New("选中的视频图层需要素材音轨，请选择带音频的视频")
		}
		if ref.reference.Field == "login_logo_file" && max(meta.Width, meta.Height) > 1024 {
			return errors.New("登录页 Logo 的宽和高均不能超过 1024 像素")
		}
	}
	if err := checkReplacementChannels(cfg, refs, next.File, meta); err != nil {
		return err
	}
	i := currentFamily(cfg, old.File)
	if i >= 0 && old != cfg.AssetVersions[i].Current {
		return errors.New("当前版本文件与登记的内容不一致，请检查目录")
	}
	var family config.AssetFamily
	if i >= 0 {
		family = cfg.AssetVersions[i]
	} else {
		family = config.AssetFamily{ID: cfg.AssetVersionFamily(old.File), Current: old}
	}
	if input.Mode == "selected" {
		i = -1
		family = config.AssetFamily{ID: cfg.AssetVersionFamily(next.File), Current: old}
	}
	if input.Mode == "rollback" {
		j := slices.Index(family.Previous, next)
		if j < 0 {
			return errors.New("回滚文件不存在于此版本历史或内容已经变化")
		}
		// Rejoining a still referenced parent must not take ownership of it.
		// Keep the separate fork available for explicit release or reuse.
		if currentFamily(cfg, next.File) >= 0 || len(replacementReferences(cfg, next.File)) != 0 {
			for _, ref := range refs {
				*ref.field = next.File
			}
			return nil
		}
		family.Previous = slices.Delete(family.Previous, j, j+1)
	} else if cfg.ReferencesAsset(next.File) {
		return errors.New("新文件已被引用或受版本保护，请使用未引用文件或从本素材历史回滚")
	}
	if len(family.Previous) >= config.MaxAssetPreviousVersions {
		return errors.New("本素材已保留 8 个历史版本，请先解除一个旧版本的保护")
	}
	family.Previous = append([]config.AssetVersion{old}, family.Previous...)
	family.Current = next
	if i < 0 {
		cfg.AssetVersions = append(cfg.AssetVersions, family)
	} else {
		cfg.AssetVersions[i] = family
	}
	if cfg.ValidateAssetVersions() != nil {
		return errors.New("素材版本标识或文件指纹冲突，或记录已达容量上限")
	}
	for _, ref := range refs {
		*ref.field = next.File
	}
	return nil
}

func checkReplacementChannels(cfg *config.Config, refs []assetReplacementRef, file string, meta assets.Metadata) error {
	selected := make(map[*string]bool, len(refs))
	for _, ref := range refs {
		if ref.reference.Kind == "virtual_source" {
			selected[ref.field] = true
		}
	}
	if len(selected) == 0 {
		return nil
	}
	for _, source := range cfg.Sources {
		channel := source.VirtualSource
		if channel == nil {
			continue
		}
		if selected[&channel.File] {
			if channel.VideoMode == "copy" {
				candidate := *channel
				candidate.File = file
				if virtualsource.ValidateCopy(candidate, meta) != nil {
					return errors.New("替换素材须符合原码直传频道的编码、尺寸、帧率和音轨设置。H.265 或 G.711 需要 MKV")
				}
			} else if channel.StartMS != 0 || channel.DurationMS != 0 {
				item := config.VirtualItem{File: file, StartMS: channel.StartMS, DurationMS: channel.DurationMS}
				if virtualsource.ValidateClipLength(item, meta, channel.FPS) != nil {
					return errors.New("替换素材无法覆盖频道已设置的入点和时长")
				}
			}
		}
		for i := range channel.Playlist {
			item := &channel.Playlist[i]
			if selected[&item.File] {
				if err := virtualsource.ValidateClipLength(*item, meta, channel.FPS); errors.Is(err, virtualsource.ErrClipCrop) {
					return errors.New("替换素材的尺寸无法覆盖节目已设置的裁剪区域")
				} else if err != nil {
					return errors.New("替换素材无法覆盖节目已设置的入点和时长")
				}
			}
		}
	}
	return nil
}

// Only the final YAML publication and reload run under Server.mu. Probes,
// streaming digests and runtime feature checks never block editor reads.
func (s *Server) replaceAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, 405, "请使用 POST 替换素材")
		return
	}
	kind, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if !sameOrigin(r) || err != nil || kind != "application/json" {
		fail(w, 403, "仅允许同源 JSON 素材替换请求")
		return
	}
	var input assetReplacementRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || !input.valid() {
		fail(w, 400, "请检查替换范围、文件名、配置版本和预检凭据")
		return
	}
	if !s.lockBundleV2(w) {
		return
	}
	defer s.configImportMu.Unlock()
	ctx, cancel := bundleV2Deadline(w, r)
	defer cancel()
	cfg, revision, err := s.read()
	if err != nil || revision != input.Revision {
		fail(w, 409, "磁盘配置已更改，请重新加载")
		return
	}
	if cfg.ValidateTemplate() != nil {
		fail(w, 422, "请先修复当前配置中的无效项")
		return
	}
	refs := replacementReferences(&cfg, input.File)
	if len(refs) > maxReplacementReferences {
		fail(w, 422, "单次替换最多检查 1024 个引用，已取消整个操作")
		return
	}
	if input.Action == "inspect" {
		respond(w, 200, s.inspectAssetFamily(&cfg, input.File, refs))
		return
	}
	chosen, err := input.choose(refs)
	if err != nil {
		fail(w, 422, err.Error())
		return
	}
	if s.gateway != nil {
		if state, _ := s.configApplication(revision); state != "applied" {
			fail(w, 409, "磁盘与运行配置不同，请先应用已有更改或完成重启")
			return
		}
	}
	catalog, err := assets.FromEnvironment()
	if err != nil {
		assetFailure(w, assets.Metadata{}, err)
		return
	}
	defer catalog.Close()
	var plans []assets.PortableMediaPlan
	var meta assets.Metadata
	if input.Mode == "release" {
		var active []string
		if s.gateway != nil {
			active = s.gateway.ActiveAssetFiles()
		}
		err = input.release(&cfg, refs, active)
	} else {
		plans, err = catalog.PlanPortableMedia(ctx, nil, []string{input.File, input.Replacement})
		if err != nil {
			assetFailure(w, assets.Metadata{}, err)
			return
		}
		if plans[0].Status != "local" || plans[1].Status != "local" || plans[0].Metadata.Kind != plans[1].Metadata.Kind {
			fail(w, 422, "新旧文件须为同类有效图片或视频，请检查文件内容、大小写冲突与探测工具")
			return
		}
		versions := [2]config.AssetVersion{}
		for i, plan := range plans {
			digest, digestErr := catalog.MediaVersionDigest(ctx, plan, i == 1)
			if digestErr != nil {
				assetFailure(w, assets.Metadata{}, digestErr)
				return
			}
			versions[i] = config.AssetVersion{File: plan.Name, SHA256: digest}
		}
		meta = plans[1].Metadata
		err = input.switchVersion(&cfg, chosen, versions[0], versions[1], meta)
	}
	if err != nil {
		fail(w, 422, err.Error())
		return
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil || len(raw) > maxConfigTemplateBytes || cfg.ValidateTemplate() != nil || (s.gateway != nil && !checkCandidate(raw)) {
		fail(w, 422, "候选配置未通过校验，请核对图层、音频、编码器和配置大小")
		return
	}
	// Bind the exact scope, both file digests (also when rejoining a fork),
	// and the resulting configuration to the preflight seen by the operator.
	signature := input
	signature.Action, signature.Plan = "", ""
	encoded, _ := json.Marshal(signature)
	fingerprint := s.revision(encoded) + s.revision(raw)
	for _, p := range plans {
		fingerprint += "/" + p.Revision()
	}
	plan := s.revision([]byte("asset-replace/" + fingerprint))
	if input.Action == "preview" {
		respond(w, 200, map[string]any{"plan": plan, "count": len(chosen), "asset": meta, "apply": s.gateway != nil})
		return
	}
	if input.Plan != plan {
		fail(w, 409, "引用、版本或文件已变化，请重新预检")
		return
	}
	s.commitAssetReplacement(ctx, w, input, catalog, plans, raw, cfg)
}

// Replacement and cleanup must also serialize with editors in other processes
// and with recovery of a partially applied solution bundle for this YAML.
func (s *Server) beginAssetCommit(w http.ResponseWriter) *bundleTransaction {
	path, err := bundlePath(s.path)
	if err != nil {
		fail(w, 409, "无法确认配置目录")
		return nil
	}
	tx, err := openBundleTransaction(path)
	if err != nil {
		fail(w, 409, "配置目录不可写或已有导入、换版或清理操作正在进行")
		return nil
	}
	if pending, err := tx.load(); err != nil || pending {
		tx.close()
		fail(w, 409, "存在未完成的方案包事务，请先恢复")
		return nil
	}
	return tx
}

func (s *Server) commitAssetReplacement(ctx context.Context, w http.ResponseWriter, input assetReplacementRequest, catalog *assets.Catalog, plans []assets.PortableMediaPlan, raw []byte, cfg config.Config) {
	tx := s.beginAssetCommit(w)
	if tx == nil {
		return
	}
	defer tx.close()
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := os.ReadFile(s.path)
	if err != nil || len(old) > maxConfigTemplateBytes || input.Revision != s.revision(old) {
		fail(w, 409, "磁盘配置已更改，请重新读取")
		return
	}
	if s.gateway != nil {
		if state, _ := s.candidateApplication(old); state != "applied" {
			fail(w, 409, "运行配置发生变化，请重新检查")
			return
		}
	}
	if input.Mode == "release" && s.gateway != nil {
		for _, name := range s.gateway.ActiveAssetFiles() {
			if strings.EqualFold(name, input.Replacement) {
				fail(w, 409, "版本仍在使用，请等待任务结束")
				return
			}
		}
	}
	if ctx.Err() != nil {
		fail(w, 408, "替换操作已超时或取消")
		return
	}
	if catalog.RecheckPortableMedia(plans) != nil {
		fail(w, 409, "素材文件发生变化，请重新预检")
		return
	}
	for _, plan := range plans {
		digest, err := catalog.MediaVersionDigest(ctx, plan, false)
		want := assetVersionDigest(cfg, plan.Name)
		if err != nil || want == "" || digest != want {
			fail(w, 409, "素材内容已变化，请重新预检")
			return
		}
	}
	if err := s.save(raw, input.Revision); err != nil {
		fail(w, 409, "无法原子保存素材引用，请刷新配置并检查写入权限")
		return
	}
	result := mask(cfg, s.revision(raw))
	result.ActiveVariableNamespaces = s.availableScopes()
	if s.gateway != nil {
		if err := s.gateway.Reload(raw); err != nil {
			if s.restoreDiskAfterFailedRollback(old, true, result.Revision) != nil {
				fail(w, 500, "运行应用与磁盘恢复均未完成，请立即检查当前配置")
				return
			}
			fail(w, 422, "运行配置未通过，已恢复原磁盘配置")
			return
		}
		result.Application = "applied"
	}
	respond(w, 200, result)
}

func assetVersionDigest(cfg config.Config, name string) string {
	for _, family := range cfg.AssetVersions {
		if strings.EqualFold(family.Current.File, name) {
			return family.Current.SHA256
		}
		for _, version := range family.Previous {
			if strings.EqualFold(version.File, name) {
				return version.SHA256
			}
		}
	}
	return ""
}
