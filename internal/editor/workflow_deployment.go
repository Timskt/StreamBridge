//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"time"

	"streambridge/internal/config"
)

var errWorkflowFile = errors.New("工作流部署文件不可读，请检查私有部署目录、文件权限和 2 MiB 上限")

type workflowFileObservation struct {
	digest      [sha256.Size]byte
	err         error
	hasher      hash.Hash
	buffer      []byte
	initialized bool
}

// ValidateWorkflowSetFile checks the same file format and revision bounds as
// starting the gateway, without creating or changing the live revision.
func ValidateWorkflowSetFile(configPath, name string) error {
	if name == "" {
		return nil
	}
	s := &Server{path: configPath}
	_, _, err := s.prepareWorkflowFileLocked(name, nil)
	return err
}

// ValidateWorkflowDeployment is safe to call before committing the gateway's
// configuration. Inline validation uses the same compiler as file imports
// without taking the editor lock or touching the current graph revision.
func ValidateWorkflowDeployment(path string, cfg *config.Config) error {
	if cfg.WorkflowSet == nil {
		if cfg.WorkflowSetFile == "" {
			return nil
		}
		validation := &Server{path: path, variableScopes: cfg.VariableNamespaces}
		_, _, err := validation.prepareWorkflowFileLocked(cfg.WorkflowSetFile, nil)
		return err
	}
	if cfg.WorkflowSetFile != "" {
		return errors.New("workflow_set 与 workflow_set_file 仅能选择一项")
	}
	validation := &Server{path: path, variableScopes: cfg.VariableNamespaces}
	_, _, err := validation.prepareInlineWorkflowDeploymentLocked(cfg.WorkflowSet.JSON())
	return err
}

func (s *Server) ConfigureWorkflowDeployment(cfg *config.Config, watch bool) error {
	if cfg.WorkflowSetFile != "" {
		return s.ConfigureWorkflowSet(cfg.WorkflowSetFile, watch)
	}
	s.workflowInlineWatch = watch
	return s.applyInlineWorkflowDeployment(cfg.WorkflowSet)
}

// Re-read the current gateway revision under workflowMu so a coalesced
// watch signal or a manual reload cannot republish an older candidate.
func (s *Server) syncWorkflowDeployment() error {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	if s.workflowDeployment.File != "" {
		return nil
	}
	set, rejected := s.gateway.WorkflowDeployment()
	if rejected {
		s.workflowDeployment.Inline = true
		s.workflowDeployment.Rejected = true
		s.workflowDeployment.Watch = s.workflowInlineWatch
		return nil
	}
	return s.applyInlineWorkflowDeploymentLocked(set)
}

func (s *Server) workflowDeploymentPending(set *config.WorkflowSet) bool {
	if set == nil {
		return false
	}
	digest := workflowInlineDigest(set.JSON())
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	return s.workflowGraphs == nil || s.workflowGraphs.Imported == nil ||
		!s.workflowGraphs.Imported.Inline || s.workflowGraphs.Imported.Digest != digest || s.workflowDeployment.Rejected
}

func (s *Server) applyInlineWorkflowDeployment(set *config.WorkflowSet) error {
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	return s.applyInlineWorkflowDeploymentLocked(set)
}

func (s *Server) applyInlineWorkflowDeploymentLocked(set *config.WorkflowSet) error {
	if set == nil {
		s.workflowDeployment = workflowDeploymentStatus{}
		return nil
	}
	s.workflowDeployment.Inline = true
	s.workflowDeployment.Watch = s.workflowInlineWatch
	next, data, err := s.prepareInlineWorkflowDeploymentLocked(set.JSON())
	if err == nil && next != nil {
		if s.publishWorkflowRevisionLocked(next, data, "restore", "") != nil {
			err = errors.New("无法保存内联工作流版本，请检查配置目录权限")
		}
	}
	if err == nil {
		s.workflowDeployment.ImportedRevision = s.workflowGraphs.Imported.Revision
	}
	s.workflowDeployment.Rejected = err != nil
	return err
}

func (s *Server) prepareInlineWorkflowDeploymentLocked(source string) (*workflowGraphState, []byte, error) {
	state, err := s.graphStateLocked()
	if err != nil {
		return nil, nil, err
	}
	digest := workflowInlineDigest(source)
	return buildWorkflowDeployment(state, []byte(source), "", digest, s.availableScopes())
}

func workflowInlineDigest(source string) string {
	sum := sha256.Sum256([]byte(source))
	return hex.EncodeToString(sum[:])
}

// ConfigureWorkflowSet initializes the declared file before HTTP or the
// workflow scheduler starts. Standalone editing never imports it implicitly.
func (s *Server) ConfigureWorkflowSet(name string, watch bool) error {
	if name == "" {
		return nil
	}
	s.workflowMu.Lock()
	defer s.workflowMu.Unlock()
	var observed workflowFileObservation
	if err := s.applyWorkflowFileLocked(name, &observed); err != nil {
		return err
	}
	s.workflowDeployment = workflowDeploymentStatus{File: name, ImportedRevision: s.workflowGraphs.Imported.Revision, Watch: watch}
	if watch {
		s.workflowWatch = func(ctx context.Context) { s.watchWorkflowFile(ctx, name, observed) }
	}
	return nil
}

func (s *Server) prepareWorkflowFileLocked(name string, observed *workflowFileObservation) (next *workflowGraphState, output []byte, resultErr error) {
	data, sum, err := readWorkflowSetFile(s.path, name, observed)
	if err != nil {
		return nil, nil, err
	}
	if observed != nil {
		if data == nil {
			return nil, nil, observed.err
		}
		observed.digest = sum
		observed.initialized = true
		defer func() { observed.err = resultErr }()
	}
	state, err := s.graphStateLocked()
	if err != nil {
		return nil, nil, err
	}
	digest := hex.EncodeToString(sum[:])
	return buildWorkflowDeployment(state, data, name, digest, s.availableScopes())
}

func buildWorkflowDeployment(state *workflowGraphState, data []byte, file, digest string, scopes config.VariableScopes) (*workflowGraphState, []byte, error) {
	// The digest covers the workflow source, not the gateway's namespaces.
	// graphStateLocked already checked the current revision. A later Web edit
	// can leave additional bindings in the unchanged deployment declaration.
	imported := state.Imported
	unchanged := imported != nil && imported.File == file && imported.Digest == digest
	if unchanged {
		if imported.Revision == state.Current.Revision {
			return nil, nil, nil
		}
		if original := state.archivedRevision(imported.Revision); original != nil {
			return nil, nil, validateGraphNamespaces(original.Graphs, scopes)
		}
	}
	// The inline document was already converted to canonical JSON by config.
	decode := parseWorkflowSet
	if file == "" {
		decode = parseWorkflowSetJSON
	}
	collection, programs, err := decode(data, false, scopes...)
	// When the original revision has been evicted, recheck the source without
	// publishing it over the newer Web revision.
	if err != nil || unchanged {
		return nil, nil, err
	}
	if !portableWorkflowDefinitions(collection.Graphs) {
		return nil, nil, errors.New("请移除工作流部署声明中的凭据和签名地址")
	}
	if state.Current.Revision >= math.MaxUint64-1 {
		return nil, nil, errors.New("工作流版本空间用尽")
	}
	marker := &workflowFileRevision{File: file, Inline: file == "", Digest: digest, Revision: state.Current.Revision + 1}
	return buildWorkflowRevision(state, collection.Graphs, programs, true, marker)
}

func (s *Server) applyWorkflowFileLocked(name string, observed *workflowFileObservation) error {
	previous := *observed
	next, data, err := s.prepareWorkflowFileLocked(name, observed)
	if err != nil || next == nil {
		return err
	}
	if err := s.publishWorkflowRevisionLocked(next, data, "restore", ""); err != nil {
		// Transient write failures can recover without a new source revision.
		*observed = previous
		return errors.New("无法保存工作流版本，请检查配置目录权限")
	}
	s.workflowDeployment.ImportedRevision = next.Current.Revision
	return nil
}

func (s *Server) watchWorkflowFile(ctx context.Context, name string, observed workflowFileObservation) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var lastError string
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		s.workflowMu.Lock()
		if ctx.Err() != nil {
			s.workflowMu.Unlock()
			return
		}
		err := s.applyWorkflowFileLocked(name, &observed)
		s.workflowDeployment.Rejected = err != nil
		s.workflowMu.Unlock()
		if err == nil {
			lastError = ""
		} else if message := err.Error(); message != lastError {
			lastError = message
			slog.Warn("workflow deployment rejected; keeping the current revision", "error", message)
		}
	}
}

func readWorkflowSetFile(configPath, name string, observed *workflowFileObservation) ([]byte, [sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	dir := configPath + ".workflows"
	if !config.ValidWorkflowSetFile(name) || CheckOutsideAssets(filepath.Join(dir, name)) != nil {
		return nil, sum, errWorkflowFile
	}
	before, err := os.Lstat(dir)
	if err != nil || !before.IsDir() || !privateWorkflowSetEntry(before) || checkPrivateFile(before) != nil {
		return nil, sum, errWorkflowFile
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, sum, errWorkflowFile
	}
	defer root.Close()
	openedRoot, err := root.Stat(".")
	if err != nil || !os.SameFile(before, openedRoot) || checkPrivateFile(openedRoot) != nil {
		return nil, sum, errWorkflowFile
	}
	entry, err := root.Lstat(name)
	if err != nil || !entry.Mode().IsRegular() || !privateWorkflowSetEntry(entry) || entry.Size() > workflowSetYAMLLimit || checkPrivateFile(entry) != nil {
		return nil, sum, errWorkflowFile
	}
	file, err := openWorkflowSetFile(root, name)
	if err != nil {
		return nil, sum, errWorkflowFile
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !sameWorkflowSetFile(entry, opened) || !privateWorkflowSetFile(file, opened) {
		return nil, sum, errWorkflowFile
	}
	if observed != nil && observed.initialized {
		// Hash in a reusable buffer. Keep the full YAML only for a new digest.
		if observed.hasher == nil {
			observed.hasher = sha256.New()
			observed.buffer = make([]byte, 8<<10)
		}
		observed.hasher.Reset()
		written, err := io.CopyBuffer(observed.hasher, io.LimitReader(file, workflowSetYAMLLimit+1), observed.buffer)
		if err != nil || written != opened.Size() {
			return nil, sum, errWorkflowFile
		}
		_ = observed.hasher.Sum(sum[:0])
	}
	var body []byte
	if observed == nil || !observed.initialized || observed.digest != sum {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return nil, sum, errWorkflowFile
		}
		body = make([]byte, opened.Size())
		if _, err := io.ReadFull(file, body); err != nil {
			return nil, sum, errWorkflowFile
		}
		sum = sha256.Sum256(body)
	}
	final, err := file.Stat()
	if err != nil || !sameWorkflowSetFile(opened, final) {
		return nil, sum, errWorkflowFile
	}
	current, err := root.Lstat(name)
	if err != nil || !sameWorkflowSetFile(final, current) {
		return nil, sum, errWorkflowFile
	}
	currentRoot, err := os.Lstat(dir)
	if err != nil || !currentRoot.IsDir() || !os.SameFile(openedRoot, currentRoot) || checkPrivateFile(currentRoot) != nil {
		return nil, sum, errWorkflowFile
	}
	return body, sum, nil
}

func sameWorkflowSetFile(a, b os.FileInfo) bool {
	return b.Mode().IsRegular() && os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}
