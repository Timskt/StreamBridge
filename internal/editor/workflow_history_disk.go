//go:build !lite && !liteweb

package editor

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
)

var errWorkflowHistoryDisk = errors.New("workflow history sidecar unavailable")

type workflowHistoryDisk struct {
	root *os.Root
	lock *os.File
	name string
}

func workflowHistoryPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), ".streambridge-workflow-runs-"+filepath.Base(configPath)+".json")
}

// The first commit can leave only a pending file after an interruption.
// Only skip the locked recovery path when both files are absent.
func workflowDiskAbsent(path string) bool {
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	_, err := os.Lstat(path + ".pending")
	return errors.Is(err, os.ErrNotExist)
}

func openWorkflowHistory(configPath string) (*workflowHistoryDisk, []workflowHistoryRecord, error) {
	disk, err := openWorkflowDisk(workflowHistoryPath(configPath))
	if err != nil {
		return nil, nil, err
	}
	records, err := disk.read()
	if err != nil || disk.remove(disk.name+".pending", workflowHistoryLimit) != nil {
		disk.close()
		return nil, nil, errWorkflowHistoryDisk
	}
	return disk, records, nil
}

func openWorkflowDisk(path string) (*workflowHistoryDisk, error) {
	if CheckOutsideAssets(path) != nil {
		return nil, errWorkflowHistoryDisk
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, errWorkflowHistoryDisk
	}
	disk := &workflowHistoryDisk{root: root, name: filepath.Base(path)}
	lockName := disk.name + ".lock"
	disk.lock, err = root.OpenFile(lockName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		disk.lock, _, err = openPrivateWorkflowHistoryFile(root, lockName, 0)
	}
	if err == nil {
		if lockBundleFile(disk.lock) != nil {
			err = errWorkflowHistoryDisk
		} else {
			entry, entryErr := root.Lstat(lockName)
			opened, openErr := disk.lock.Stat()
			if entryErr != nil || openErr != nil || !privateVariableEntry(entry, 0) ||
				!sameWorkflowSetFile(entry, opened) || !privateWorkflowSetFile(disk.lock, opened) {
				err = errWorkflowHistoryDisk
			}
		}
	}
	if err != nil {
		disk.close()
		return nil, errWorkflowHistoryDisk
	}
	return disk, nil
}

func (disk *workflowHistoryDisk) close() {
	if disk.lock != nil {
		_ = disk.lock.Close()
	}
	_ = disk.root.Close()
}

func openPrivateWorkflowHistoryFile(root *os.Root, name string, limit int64) (*os.File, os.FileInfo, error) {
	entry, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !privateVariableEntry(entry, limit) {
		return nil, nil, errWorkflowHistoryDisk
	}
	file, err := openWorkflowSetFile(root, name)
	if err != nil {
		return nil, nil, errWorkflowHistoryDisk
	}
	opened, err := file.Stat()
	if err != nil || !sameWorkflowSetFile(entry, opened) || !privateWorkflowSetFile(file, opened) {
		_ = file.Close()
		return nil, nil, errWorkflowHistoryDisk
	}
	return file, entry, nil
}

func (disk *workflowHistoryDisk) read() ([]workflowHistoryRecord, error) {
	data, err := disk.readPrivate(workflowHistoryLimit)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var state workflowHistoryDiskState
	if decodeWorkflowPayload(data, &state) != nil || state.Schema != 1 || len(state.Records) > workflowHistoryCount {
		return nil, errWorkflowHistoryDisk
	}
	seen := make(map[string]struct{}, len(state.Records))
	for _, record := range state.Records {
		if !validWorkflowHistoryRecord(record) {
			return nil, errWorkflowHistoryDisk
		}
		if _, exists := seen[record.ID]; exists {
			return nil, errWorkflowHistoryDisk
		}
		seen[record.ID] = struct{}{}
	}
	return state.Records, nil
}

func (disk *workflowHistoryDisk) readPrivate(limit int64) ([]byte, error) {
	file, entry, err := openPrivateWorkflowHistoryFile(disk.root, disk.name, limit)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	current, statErr := disk.root.Lstat(disk.name)
	if err != nil || statErr != nil || !sameWorkflowSetFile(entry, current) || int64(len(data)) != entry.Size() {
		return nil, errWorkflowHistoryDisk
	}
	return data, nil
}

func (disk *workflowHistoryDisk) remove(name string, limit int64) error {
	file, entry, err := openPrivateWorkflowHistoryFile(disk.root, name, limit)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	current, statErr := disk.root.Lstat(name)
	if file.Close() != nil || statErr != nil || !sameWorkflowSetFile(entry, current) {
		return errWorkflowHistoryDisk
	}
	return disk.root.Remove(name)
}

func encodeWorkflowHistory(records []workflowHistoryRecord) ([]byte, int, error) {
	state := struct {
		Schema  int               `json:"schema"`
		Records []json.RawMessage `json:"records"`
	}{Schema: 1, Records: make([]json.RawMessage, len(records))}
	cut, size := len(records), len(`{"schema":1,"records":[]}`)
	for i := len(records) - 1; i >= 0; i-- {
		data, err := json.Marshal(records[i])
		if err != nil {
			return nil, 0, err
		}
		if size+1+len(data) > workflowHistoryLimit {
			break
		}
		size += 1 + len(data)
		state.Records[i] = data
		cut = i
	}
	state.Records = state.Records[cut:]
	data, err := json.Marshal(state)
	return data, cut, err
}

func (disk *workflowHistoryDisk) write(records *[]workflowHistoryRecord) error {
	if len(*records) == 0 {
		return disk.remove(disk.name, workflowHistoryLimit)
	}
	data, cut, err := encodeWorkflowHistory(*records)
	if err != nil || len(data) > workflowHistoryLimit || cut == len(*records) {
		return errWorkflowHistoryDisk
	}
	*records = slices.Delete(*records, 0, cut)
	return disk.replace(data, workflowHistoryLimit)
}

func (disk *workflowHistoryDisk) replace(data []byte, limit int64) error {
	file, _, err := openPrivateWorkflowHistoryFile(disk.root, disk.name, limit)
	if !errors.Is(err, os.ErrNotExist) && (err != nil || file.Close() != nil) {
		return errWorkflowHistoryDisk
	}
	name := disk.name + ".pending"
	tmp, err := disk.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errWorkflowHistoryDisk
	}
	defer disk.root.Remove(name)
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if errors.Join(err, tmp.Close()) != nil {
		return errWorkflowHistoryDisk
	}
	return disk.root.Rename(name, disk.name)
}
