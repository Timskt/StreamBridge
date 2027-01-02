//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
)

const (
	bundleTransactionSuffix = ".streambridge-bundle.json"
	bundleTransactionLimit  = 16 << 10
)

var errBundleLocked = errors.New("solution bundle import or recovery is already in progress")

type bundleFileVersion struct {
	Exists bool              `json:"exists"`
	Digest [sha256.Size]byte `json:"sha256"`
}

func bundleVersion(data []byte) bundleFileVersion {
	if data == nil {
		return bundleFileVersion{}
	}
	return bundleFileVersion{Exists: true, Digest: sha256.Sum256(data)}
}

type bundleWorkflowChange struct {
	Before bundleFileVersion `json:"before"`
	After  bundleFileVersion `json:"after"`
}

type bundleRecoveryMedia struct {
	Name string            `json:"name"`
	Size int64             `json:"size"`
	Hash [sha256.Size]byte `json:"sha256"`
}

type bundleJournal struct {
	Version     int                   `json:"version"`
	Stage       string                `json:"stage"`
	AssetRoot   string                `json:"asset_root,omitempty"`
	Before      bundleFileVersion     `json:"before"`
	After       bundleFileVersion     `json:"after"`
	Workflow    *bundleWorkflowChange `json:"workflow,omitempty"`
	Media       []bundleRecoveryMedia `json:"media,omitempty"`
	Assets      []string              `json:"assets,omitempty"`
	StageOnly   bool                  `json:"stage_only,omitempty"`
	CleanupOnly bool                  `json:"cleanup_only,omitempty"`
}

type bundleTransaction struct {
	path    string
	dir     *os.Root
	lock    *os.File
	journal bundleJournal
}

func bundlePath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", errBundleRecovery
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return "", errBundleRecovery
	}
	return filepath.Join(parent, filepath.Base(absolute)), nil
}

func openBundleTransaction(path string) (*bundleTransaction, error) {
	if err := CheckOutsideAssets(path); err != nil {
		return nil, errBundleRecovery
	}
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, errBundleRecovery
	}
	name := filepath.Base(path) + bundleTransactionSuffix + ".lock"
	file, err := dir.OpenFile(name, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		dir.Close()
		return nil, errBundleRecovery
	}
	info, err := file.Stat()
	actual, actualErr := dir.Lstat(name)
	if err != nil || actualErr != nil || !info.Mode().IsRegular() || !actual.Mode().IsRegular() || !os.SameFile(info, actual) || checkPrivateFile(info) != nil {
		file.Close()
		dir.Close()
		return nil, errBundleRecovery
	}
	if lockBundleFile(file) != nil {
		file.Close()
		dir.Close()
		return nil, errBundleLocked
	}
	actual, err = dir.Lstat(name)
	if err != nil || !actual.Mode().IsRegular() || !os.SameFile(info, actual) {
		file.Close()
		dir.Close()
		return nil, errBundleRecovery
	}
	return &bundleTransaction{path: path, dir: dir, lock: file}, nil
}

func (tx *bundleTransaction) close() {
	_ = tx.lock.Close()
	_ = tx.dir.Close()
}

func (tx *bundleTransaction) journalName() string {
	return filepath.Base(tx.path) + bundleTransactionSuffix
}

func (tx *bundleTransaction) backupName() string { return tx.journalName() + ".workflow-before" }

func (tx *bundleTransaction) uploadName() string { return tx.journalName() + ".upload" }

func (tx *bundleTransaction) read(name string, limit int, private bool) ([]byte, error) {
	before, err := tx.dir.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !before.Mode().IsRegular() || before.Size() > int64(limit) || private && checkPrivateFile(before) != nil {
		return nil, errBundleRecovery
	}
	file, err := openWorkflowSetFile(tx.dir, name)
	if err != nil {
		return nil, errBundleRecovery
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) || private && (!privateWorkflowSetFile(file, opened) || checkPrivateFile(opened) != nil) {
		return nil, errBundleRecovery
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	after, statErr := tx.dir.Lstat(name)
	if err != nil || statErr != nil || len(data) > limit || int64(len(data)) != before.Size() || !after.Mode().IsRegular() || !os.SameFile(before, after) || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return nil, errBundleRecovery
	}
	return data, nil
}

func (tx *bundleTransaction) load() (bool, error) {
	data, err := tx.read(tx.journalName(), bundleTransactionLimit, true)
	if err != nil || data == nil {
		return false, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&tx.journal) != nil || decoder.Decode(new(any)) != io.EOF || !tx.journal.valid() {
		return false, errBundleRecovery
	}
	return true, nil
}

func (j bundleJournal) valid() bool {
	if j.Version != 1 || !assets.ValidPortableStage(j.Stage) || j.AssetRoot != "" && (!filepath.IsAbs(j.AssetRoot) || filepath.Clean(j.AssetRoot) != j.AssetRoot) || len(j.Assets) > bundleV2MediaCount || len(j.Media) > len(j.Assets) || (len(j.Assets) == 0) != (j.AssetRoot == "") {
		return false
	}
	seen := make(map[string]struct{}, len(j.Assets))
	for _, name := range j.Assets {
		key := strings.ToLower(name)
		if _, err := assets.PortableMediaName(name); err != nil {
			return false
		}
		if _, exists := seen[key]; exists {
			return false
		}
		seen[key] = struct{}{}
	}
	if j.StageOnly {
		return !j.CleanupOnly && j.Before == (bundleFileVersion{}) && j.After == (bundleFileVersion{}) && j.Workflow == nil && len(j.Media) == 0
	}
	if !j.After.Exists || j.Workflow != nil && !j.Workflow.After.Exists {
		return false
	}
	clear(seen)
	var total int64
	for _, item := range j.Media {
		limit, err := assets.PortableMediaName(item.Name)
		if err != nil || item.Size < 1 || item.Size > limit || !slices.Contains(j.Assets, item.Name) {
			return false
		}
		name := strings.ToLower(item.Name)
		if _, exists := seen[name]; exists {
			return false
		}
		seen[name] = struct{}{}
		total += item.Size
	}
	return total <= bundleV2MediaLimit
}

func (tx *bundleTransaction) store(journal bundleJournal) error {
	data, err := json.Marshal(journal)
	if err != nil || len(data) > bundleTransactionLimit || !journal.valid() {
		return errBundleRecovery
	}
	if err := tx.write(tx.journalName(), data); err != nil {
		return errBundleRecovery
	}
	tx.journal = journal
	return nil
}

func (tx *bundleTransaction) write(name string, data []byte) error {
	temporary := tx.pendingName(name)
	if err := tx.remove(temporary); err != nil {
		return err
	}
	file, err := tx.dir.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errBundleRecovery
	}
	defer tx.remove(temporary)
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if errors.Join(err, file.Close()) != nil || tx.dir.Rename(temporary, name) != nil {
		return errBundleRecovery
	}
	return nil
}

func (tx *bundleTransaction) pendingName(name string) string {
	if name == filepath.Base(tx.path)+workflowGraphSuffix {
		return tx.journalName() + ".workflow.pending"
	}
	return name + ".pending"
}

func (tx *bundleTransaction) remove(name string) error {
	if err := tx.dir.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errBundleRecovery
	}
	return nil
}

func (tx *bundleTransaction) begin() error {
	return tx.store(bundleJournal{Version: 1, Stage: assets.NewPortableStageName(), StageOnly: true})
}

func (tx *bundleTransaction) useCatalog(catalog *assets.Catalog, root string, media []assets.PortableMedia) error {
	root, err := filepath.EvalSymlinks(root)
	if err != nil || !catalog.PortableRootMatches(root) {
		return assets.ErrDirectory
	}
	journal := tx.journal
	journal.AssetRoot = root
	for _, item := range media {
		journal.Assets = append(journal.Assets, item.Name)
	}
	return tx.store(journal)
}

func (tx *bundleTransaction) prepare(bundle solutionBundleV2, plans []assets.PortableMediaPlan, before, previousWorkflow, workflowData []byte) error {
	journal := tx.journal
	journal.StageOnly = false
	journal.Before = bundleVersion(before)
	journal.After = bundleVersion(bundle.ConfigYAML)
	if workflowData != nil {
		journal.Workflow = &bundleWorkflowChange{Before: bundleVersion(previousWorkflow), After: bundleVersion(workflowData)}
		if previousWorkflow != nil {
			if err := tx.write(tx.backupName(), previousWorkflow); err != nil {
				return errBundleRecovery
			}
		}
	}
	added := make(map[string]bool, len(plans))
	for _, plan := range plans {
		added[plan.Name] = plan.Status == "add"
	}
	for _, item := range bundle.Media {
		if added[item.Name] {
			journal.Media = append(journal.Media, bundleRecoveryMedia{Name: item.Name, Size: item.Size, Hash: item.Hash})
		}
	}
	return tx.store(journal)
}

func (tx *bundleTransaction) cleanup(catalog *assets.Catalog) error {
	if tx.journal.AssetRoot != "" {
		if catalog == nil || !catalog.PortableRootMatches(tx.journal.AssetRoot) || catalog.DiscardPortableStage(tx.journal.Stage, tx.journal.Assets) != nil {
			return errBundleRecovery
		}
	}
	for _, name := range []string{tx.backupName(), tx.pendingName(tx.backupName()), tx.pendingName(filepath.Base(tx.path) + workflowGraphSuffix), tx.uploadName(), tx.pendingName(tx.journalName())} {
		if err := tx.remove(name); err != nil {
			return err
		}
	}
	return tx.remove(tx.journalName())
}

func (tx *bundleTransaction) recover(ctx context.Context, catalog *assets.Catalog, server *Server) error {
	j := tx.journal
	if j.AssetRoot != "" && (catalog == nil || !catalog.PortableRootMatches(j.AssetRoot)) {
		return errBundleRecovery
	}
	if j.StageOnly || j.CleanupOnly {
		return tx.cleanup(catalog)
	}
	if j.AssetRoot != "" && !catalog.HasPortableStage(j.Stage) {
		return errBundleRecovery
	}
	configName := filepath.Base(tx.path)
	current, err := tx.read(configName, maxConfigTemplateBytes, false)
	if err != nil {
		return err
	}
	version := bundleVersion(current)
	// Unchanged YAML cannot distinguish the rename. An exact new workflow
	// state is sufficient there because media publication always comes first.
	committed := version == j.After && (j.Before != j.After || tx.workflowCommitted(configName+workflowGraphSuffix, j.Workflow))
	if !committed && version != j.Before {
		return errBundleRecovery
	}
	if err := tx.recoverWorkflow(configName+workflowGraphSuffix, j.Workflow, committed); err != nil {
		return err
	}
	if !committed && len(j.Media) != 0 {
		var template config.Config
		if current != nil {
			template, err = config.ParseTemplate(current)
			if err != nil {
				return errBundleRecovery
			}
		}
		for _, item := range j.Media {
			asset := assets.PortableMedia{Name: item.Name, Size: item.Size, Hash: item.Hash}
			remove := func(unlink func() error) error {
				disk, err := tx.read(configName, maxConfigTemplateBytes, false)
				if err != nil || bundleVersion(disk) != version {
					return errBundleRecovery
				}
				if template.ReferencesAsset(item.Name) {
					return nil
				}
				if server != nil && server.gateway != nil {
					_, err := server.gateway.RemoveAssetIfUnused(item.Name, unlink)
					return err
				}
				return unlink()
			}
			if err := catalog.RecoverPortableLink(ctx, j.Stage, asset, remove); err != nil && !errors.Is(err, assets.ErrChanged) {
				return errBundleRecovery
			}
		}
	}
	if committed {
		for _, item := range j.Media {
			asset := assets.PortableMedia{Name: item.Name, Size: item.Size, Hash: item.Hash}
			if catalog.RecoverPortableLink(ctx, j.Stage, asset, nil) != nil {
				return errBundleRecovery
			}
		}
	}
	return tx.markComplete(catalog)
}

func (tx *bundleTransaction) workflowCommitted(name string, change *bundleWorkflowChange) bool {
	if change == nil {
		return false
	}
	current, err := tx.read(name, workflowGraphDiskLimit, true)
	return err == nil && bundleVersion(current) == change.After
}

func (tx *bundleTransaction) markComplete(catalog *assets.Catalog) error {
	journal := tx.journal
	journal.CleanupOnly = true
	if err := tx.store(journal); err != nil {
		return err
	}
	return tx.cleanup(catalog)
}

func (tx *bundleTransaction) recoverWorkflow(name string, change *bundleWorkflowChange, committed bool) error {
	if change == nil {
		return nil
	}
	data, err := tx.read(name, workflowGraphDiskLimit, true)
	if err != nil {
		return err
	}
	current := bundleVersion(data)
	if committed && current == change.After || !committed && current == change.Before {
		return nil
	}
	if committed || current != change.After {
		return errBundleRecovery
	}
	previous, err := tx.read(tx.backupName(), workflowGraphDiskLimit, true)
	if err != nil || bundleVersion(previous) != change.Before {
		return errBundleRecovery
	}
	disk, err := tx.read(name, workflowGraphDiskLimit, true)
	if err != nil || bundleVersion(disk) != change.After {
		return errBundleRecovery
	}
	if previous == nil {
		return tx.remove(name)
	}
	return tx.write(name, previous)
}

// RecoverSolutionBundle runs before Standard loads the gateway YAML or starts
// workflow execution. A missing journal has no persistent cost. A concurrent
// save, changed root or conflicting configuration stops recovery conservatively.
func RecoverSolutionBundle(configPath string) error {
	if _, err := os.Lstat(configPath + bundleTransactionSuffix); errors.Is(err, os.ErrNotExist) {
		if _, err := os.Lstat(configPath + bundleTransactionSuffix + ".pending"); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return errBundleRecovery
		}
	} else if err != nil {
		return errBundleRecovery
	}
	path, err := bundlePath(configPath)
	if err != nil {
		return err
	}
	tx, err := openBundleTransaction(path)
	if err != nil {
		return err
	}
	defer tx.close()
	found, err := tx.load()
	if err != nil {
		return err
	}
	if !found {
		return tx.remove(tx.journalName() + ".pending")
	}
	var catalog *assets.Catalog
	if tx.journal.AssetRoot != "" {
		catalog, err = assets.FromEnvironment()
		if err != nil {
			return errBundleRecovery
		}
		defer catalog.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := tx.recover(ctx, catalog, nil); err != nil {
		return fmt.Errorf("%w: check the private transaction, configuration, workflows and asset directory before restarting", errBundleRecovery)
	}
	slog.Info("Recovered interrupted solution bundle operation")
	return nil
}
