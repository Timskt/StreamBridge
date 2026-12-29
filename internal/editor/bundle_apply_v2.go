//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

func (s *Server) finalizeBundleV2(w http.ResponseWriter, r *http.Request, ctx context.Context, bundle solutionBundleV2, catalog *assets.Catalog, stage *assets.PortableMediaStage, media []assets.PortableMediaPlan, revision, hash string, save bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	current, actualRevision, err := s.read()
	if err != nil {
		fail(w, http.StatusBadRequest, "当前配置不可读，请先修复配置")
		return
	}
	if actualRevision != revision {
		fail(w, http.StatusConflict, "磁盘配置已更改，请重新加载并预检")
		return
	}
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	workflows, err := s.graphStateLocked()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
		return
	}
	preview := bundleV2Preview{
		configImportPreview: configImportPreview{configPreview: previewConfig(current, bundle.Config)},
		Media:               media, WorkflowRevision: strconv.FormatUint(workflows.Current.Revision, 10),
	}
	for _, plan := range media {
		if plan.Status == "conflict" || plan.Status == "missing" {
			preview.Blocked = true
		}
	}
	merged := planBundleV2Workflows(&preview, workflows.Current.Graphs, bundle.Workflows)
	if s.gateway != nil {
		preview.Application, preview.Restart = s.candidateApplication(bundle.ConfigYAML)
		if resolved, err := config.Parse(bundle.ConfigYAML); err != nil || resolved.Validate() != nil {
			preview.Application, preview.Restart = "invalid", false
		}
	}
	if preview.Blocked {
		if save {
			respond(w, http.StatusConflict, preview)
		} else {
			respond(w, http.StatusOK, preview)
		}
		return
	}
	var next *workflowGraphState
	var workflowData []byte
	if len(preview.AddedWorkflows) != 0 {
		if workflows.Current.Revision >= math.MaxUint64-1 {
			fail(w, http.StatusConflict, "工作流版本空间用尽")
			return
		}
		programs, err := compileEditorGraphs(merged)
		if err != nil {
			fail(w, http.StatusUnprocessableEntity, "合并后的工作流超过容量或定义无效")
			return
		}
		var ok bool
		next, workflowData, ok = prepareWorkflowRevision(w, workflows, merged, programs, true)
		if !ok {
			return
		}
	}
	encodedPlan, err := json.Marshal(preview.Media)
	if err != nil {
		fail(w, http.StatusInternalServerError, "无法校验方案包预检结果")
		return
	}
	planDigest := fmt.Appendf(nil, "%s:%s:%s:%s", revision, preview.WorkflowRevision, hash, encodedPlan)
	for _, item := range media {
		planDigest = fmt.Appendf(planDigest, ":%s", item.Revision())
	}
	preview.Plan = s.revision(planDigest)
	if !save {
		respond(w, http.StatusOK, preview)
		return
	}
	if r.Header.Get("X-Bundle-Plan") != preview.Plan {
		fail(w, http.StatusConflict, "包内容、素材或工作流已变更，请重新预检")
		return
	}
	if ctx.Err() != nil {
		fail(w, http.StatusRequestTimeout, "方案包操作已超时或取消")
		return
	}
	if catalog != nil && catalog.RecheckPortableMedia(media) != nil {
		fail(w, http.StatusConflict, "素材已变更，请重新预检")
		return
	}
	if err := s.saveBundleV2(ctx, bundle, stage, media, revision, workflows, next, workflowData); err != nil {
		switch {
		case errors.Is(err, errBundleRecovery):
			fail(w, http.StatusInternalServerError, "写入失败，部分新增文件无法自动回收。请核对素材库和工作流状态")
		case errors.Is(err, errConflict), errors.Is(err, assets.ErrExists), errors.Is(err, assets.ErrChanged):
			fail(w, http.StatusConflict, "磁盘配置或素材已变更，请重新预检")
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			fail(w, http.StatusRequestTimeout, "方案包操作已超时或取消")
		default:
			fail(w, http.StatusInternalServerError, "无法写入方案包，请检查配置、工作流和素材目录权限")
		}
		return
	}
	result := mask(bundle.Config, s.revision(bundle.ConfigYAML))
	result.Application, result.RestartRequired = s.configApplication(result.Revision)
	if preview.Application == "invalid" {
		result.Application, result.RestartRequired = "invalid", false
	}
	preview.Application, preview.Restart = result.Application, result.RestartRequired
	preview.Plan = ""
	if next != nil {
		preview.WorkflowRevision = strconv.FormatUint(next.Current.Revision, 10)
	}
	respond(w, http.StatusOK, struct {
		document
		Preview bundleV2Preview `json:"preview"`
	}{document: result, Preview: preview})
}

func planBundleV2Workflows(preview *bundleV2Preview, current, incoming []workflowGraphDefinition) []workflowGraphDefinition {
	byID := make(map[string]workflowGraphDefinition, len(current))
	for _, graph := range current {
		byID[strings.ToLower(graph.ID)] = graph
	}
	merged := slices.Clone(current)
	for _, graph := range incoming {
		key := strings.ToLower(graph.ID)
		prior, exists := byID[key]
		if exists {
			// A running same-definition graph keeps its local pause state.
			prior.Paused = true
			if prior.ID == graph.ID && bytes.Equal(canonicalWorkflowGraph(prior), canonicalWorkflowGraph(graph)) {
				preview.ReusedWorkflows = append(preview.ReusedWorkflows, graph.ID)
				continue
			}
			preview.WorkflowConflicts = append(preview.WorkflowConflicts, graph.ID)
			preview.Blocked = true
			continue
		}
		byID[key] = graph
		preview.AddedWorkflows = append(preview.AddedWorkflows, graph.ID)
		merged = append(merged, graph)
	}
	return merged
}

var errBundleRecovery = errors.New("solution bundle recovery incomplete")

func (s *Server) saveBundleV2(ctx context.Context, bundle solutionBundleV2, stage *assets.PortableMediaStage, media []assets.PortableMediaPlan, revision string, current, next *workflowGraphState, workflowData []byte) (err error) {
	// Commit the config last: even a file watcher cannot see a YAML revision
	// referring to an unfinished copy. Imported graphs are paused and the
	// in-memory graph revision is swapped only after config commit.
	if stage != nil {
		defer func() {
			if err != nil && stage.Rollback() != nil {
				slog.Warn("solution bundle media rollback incomplete")
				err = errors.Join(err, errBundleRecovery)
			}
		}()
		if err := stage.Publish(ctx, media); err != nil {
			return err
		}
	}
	if next != nil {
		path := s.path + workflowGraphSuffix
		previous, backupErr := readBundleWorkflowBackup(path)
		if backupErr != nil || !sameBundleWorkflowState(previous, current) {
			return errConflict
		}
		if err := atomicPrivateWrite(path, workflowData); err != nil {
			return err
		}
		defer func() {
			if err == nil {
				return
			}
			if restoreBundleWorkflow(path, workflowData, previous) != nil {
				slog.Warn("solution bundle workflow rollback incomplete")
				err = errors.Join(err, errBundleRecovery)
			}
		}()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.save(bundle.ConfigYAML, revision); err != nil {
		return err
	}
	if next != nil {
		s.workflowGraphs = next
		s.syncWorkflowScheduleLocked("bundle", "")
		s.workflowInput.replay.restrict(next)
	}
	return nil
}

func sameBundleWorkflowState(previous []byte, expected *workflowGraphState) bool {
	if previous == nil {
		return expected.Current.Revision == 0
	}
	var disk workflowGraphState
	if decodeWorkflowPayload(previous, &disk) != nil || disk.Current.Revision != expected.Current.Revision {
		return false
	}
	actual, err := json.Marshal(disk)
	if err != nil {
		return false
	}
	want, err := json.Marshal(expected)
	return err == nil && bytes.Equal(actual, want)
}

func readBundleWorkflowBackup(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() > workflowGraphDiskLimit || checkPrivateFile(info) != nil {
		return nil, errConflict
	}
	body, err := os.ReadFile(path)
	if err != nil || int64(len(body)) != info.Size() {
		return nil, errConflict
	}
	return body, nil
}

func restoreBundleWorkflow(path string, expected, previous []byte) error {
	current, err := readBundleWorkflowBackup(path)
	if err != nil || !bytes.Equal(current, expected) {
		return errConflict
	}
	if previous == nil {
		return os.Remove(path)
	}
	return atomicPrivateWrite(path, previous)
}
