//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

func (s *Server) finalizeBundleV2(w http.ResponseWriter, r *http.Request, ctx context.Context, bundle solutionBundleV2, catalog *assets.Catalog, tx *bundleTransaction, stage *assets.PortableMediaStage, media []assets.PortableMediaPlan, revision, hash string, save bool) {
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
	if !slices.Equal(current.VariableNamespaces, bundle.Config.VariableNamespaces) || current.HasWorkflowDeployment() || current.VariablePersistence != nil || len(current.AssetVersions) != 0 {
		bundle.Config.AssetVersions = current.AssetVersions
		bundle.Config.WorkflowSetFile = current.WorkflowSetFile
		bundle.Config.WorkflowSet = current.WorkflowSet
		bundle.Config.VariablePersistence = current.VariablePersistence
		bundle.Config.VariableNamespaces = current.VariableNamespaces
		if bundle.Config.ValidateTemplate() != nil {
			fail(w, http.StatusUnprocessableEntity, "方案包与本机设置不兼容，请核对已声明的变量命名空间")
			return
		}
		bundle.ConfigYAML, err = yaml.Marshal(bundle.Config)
		if err != nil || len(bundle.ConfigYAML) > maxConfigTemplateBytes {
			fail(w, http.StatusUnprocessableEntity, "合并本机设置后配置超过限制")
			return
		}
	}
	application, restart := s.candidateApplication(bundle.ConfigYAML)
	if s.gateway != nil {
		if resolved, err := config.Parse(bundle.ConfigYAML); err != nil || resolved.Validate() != nil {
			application, restart = "invalid", false
		}
	}
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	workflows, err := s.graphStateLocked()
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "工作流定义暂不可用")
		return
	}
	preview := bundleV2Preview{
		configImportPreview: configImportPreview{configPreview: previewConfig(current, bundle.Config), Application: application},
		Media:               media, WorkflowRevision: strconv.FormatUint(workflows.Current.Revision, 10),
	}
	for _, plan := range media {
		if plan.Status == "conflict" || plan.Status == "missing" {
			preview.Blocked = true
		}
	}
	merged := planBundleV2Workflows(&preview, workflows.Current.Graphs, bundle.Workflows)
	if s.gateway != nil {
		preview.Restart = restart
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
		programs, err := compileEditorGraphs(merged, s.availableScopes()...)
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
	if err := s.saveBundleV2(ctx, bundle, catalog, tx, stage, media, revision, workflows, next, workflowData); err != nil {
		switch {
		case errors.Is(err, errBundleRecovery):
			fail(w, http.StatusInternalServerError, "方案包事务未完成。请核对配置、工作流和素材目录，再用原路径重启恢复")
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
	result.ActiveVariableNamespaces = s.availableScopes()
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

func (s *Server) saveBundleV2(ctx context.Context, bundle solutionBundleV2, catalog *assets.Catalog, tx *bundleTransaction, stage *assets.PortableMediaStage, media []assets.PortableMediaPlan, revision string, current, next *workflowGraphState, workflowData []byte) (err error) {
	before, err := tx.read(filepath.Base(tx.path), maxConfigTemplateBytes, false)
	if err != nil {
		return err
	}
	if before == nil && revision != "new" || before != nil && s.revision(before) != revision {
		return errConflict
	}
	var previous []byte
	if next != nil {
		previous, err = tx.read(filepath.Base(tx.path)+workflowGraphSuffix, workflowGraphDiskLimit, true)
		if err != nil || !sameBundleWorkflowState(previous, current) {
			return errConflict
		}
	}
	if err := tx.prepare(bundle, media, before, previous, workflowData); err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		recovery, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if tx.recover(recovery, catalog, s) != nil {
			err = errors.Join(err, errBundleRecovery)
		}
	}()
	return s.publishBundleV2(ctx, bundle, catalog, tx, stage, media, revision, next, workflowData)
}

func (s *Server) publishBundleV2(ctx context.Context, bundle solutionBundleV2, catalog *assets.Catalog, tx *bundleTransaction, stage *assets.PortableMediaStage, media []assets.PortableMediaPlan, revision string, next *workflowGraphState, workflowData []byte) error {
	// Commit the config last: even a file watcher cannot see a YAML revision
	// referring to an unfinished copy. Imported graphs are paused and the
	// in-memory graph revision is swapped only after config commit.
	if stage != nil {
		if err := stage.Publish(ctx, media); err != nil {
			return err
		}
	}
	if next != nil {
		name := filepath.Base(tx.path) + workflowGraphSuffix
		previous, backupErr := tx.read(name, workflowGraphDiskLimit, true)
		if backupErr != nil || bundleVersion(previous) != tx.journal.Workflow.Before {
			return errConflict
		}
		if err := tx.write(name, workflowData); err != nil {
			return err
		}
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
		s.restrictWorkflowEvidenceLocked(next)
	}
	return tx.markComplete(catalog)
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
