//go:build !lite && !liteweb

package editor

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

const workflowCheckpointLimit = 8 << 10

var errWorkflowCheckpoint = errors.New("invalid workflow schedule checkpoint")

// Checkpoints store only a scheduling cursor, never an event or action result.
// A different published definition revision starts without a recovery cursor.
type workflowCheckpoints struct {
	Schema   int                           `json:"schema"`
	Revision uint64                        `json:"revision"`
	Saved    time.Time                     `json:"saved"`
	Graphs   map[string]workflowCheckpoint `json:"graphs"`
}

type workflowCheckpoint struct {
	Observed time.Time `json:"observed"`
	Next     time.Time `json:"next,omitzero"`
	Date     string    `json:"date,omitempty"`
}

func workflowCheckpointPath(path string) string {
	return filepath.Join(filepath.Dir(path), ".streambridge-schedule-"+filepath.Base(path)+".json")
}

func readWorkflowCheckpoints(path string) (workflowCheckpoints, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return workflowCheckpoints{}, err
	}
	defer root.Close()
	var checkpoint workflowCheckpoints
	data, _, err := readWorkflowCheckpointFile(root, filepath.Base(path))
	if err != nil {
		return checkpoint, err
	}
	if json.Unmarshal(data, &checkpoint) != nil || checkpoint.Schema != 1 || len(checkpoint.Graphs) > workflowGraphLimit {
		return workflowCheckpoints{}, errWorkflowCheckpoint
	}
	return checkpoint, nil
}

func readWorkflowCheckpointFile(root *os.Root, name string) ([]byte, os.FileInfo, error) {
	file, entry, err := openPrivateWorkflowHistoryFile(root, name, workflowCheckpointLimit)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
		return nil, nil, errWorkflowCheckpoint
	}
	data, err := io.ReadAll(io.LimitReader(file, workflowCheckpointLimit+1))
	closeErr := file.Close()
	current, statErr := root.Lstat(name)
	if err != nil || closeErr != nil || statErr != nil || !sameWorkflowSetFile(entry, current) || int64(len(data)) != entry.Size() {
		return nil, nil, errWorkflowCheckpoint
	}
	return data, entry, nil
}

func (s *Server) removeWorkflowCheckpoints() {
	digest := s.workflowSchedule.checkpointHash
	if digest == ([sha256.Size]byte{}) {
		return
	}
	if err := retireWorkflowCheckpoints(workflowCheckpointPath(s.path), digest); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("could not remove unused workflow schedule checkpoint")
	}
	s.workflowSchedule.checkpointHash = [sha256.Size]byte{}
}

func retireWorkflowCheckpoints(path string, digest [sha256.Size]byte) error {
	if err := CheckOutsideAssets(path); err != nil {
		return err
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	name := filepath.Base(path)
	data, entry, err := readWorkflowCheckpointFile(root, name)
	if err != nil {
		return err
	}
	// Retire only the last bytes this instance published. A valid checkpoint
	// installed by another process or an operator may have the same name.
	current, statErr := root.Lstat(name)
	if statErr != nil || !sameWorkflowSetFile(entry, current) || sha256.Sum256(data) != digest {
		return errWorkflowCheckpoint
	}
	return root.Remove(name)
}

func (s *Server) syncWorkflowCheckpoints(now time.Time, starting bool) {
	triggers := s.workflowSchedule.triggers
	if starting {
		current := s.workflowGraphs.Current
		checkpoint, err := readWorkflowCheckpoints(workflowCheckpointPath(s.path))
		if err == nil && checkpoint.Revision == current.Revision && checkpoint.Saved.Equal(current.Saved) {
			for id, trigger := range triggers {
				if cursor, ok := checkpoint.Graphs[id]; ok {
					trigger.restoreCursor(now, cursor)
				}
			}
		}
	} else {
		// Publication and dispatch are serialized. Pending recovery belongs to
		// the old revision and must never run an updated action.
		for _, trigger := range triggers {
			if !trigger.recover.IsZero() {
				trigger.recover = time.Time{}
				trigger.observed = now
				switch trigger.Kind {
				case "interval":
					trigger.Next = now.Add(trigger.interval)
				case "calendar_interval":
					trigger.Next = trigger.nextCalendarInterval(now)
				case "calendar":
					trigger.Next, _ = trigger.nextCalendarWindow(now)
				}
			}
		}
	}
	s.saveWorkflowCheckpoints()
}

func (t *workflowTrigger) restoreCursor(now time.Time, cursor workflowCheckpoint) {
	if t.catchUp == 0 || cursor.Observed.IsZero() || cursor.Observed.After(now) {
		return
	}
	switch t.Kind {
	case "interval":
		if cursor.Next.IsZero() || !cursor.Next.After(cursor.Observed) || cursor.Next.Sub(cursor.Observed) > t.interval {
			return
		}
		// Attach the current monotonic clock to the persisted wall clock slot.
		delay := cursor.Next.Sub(now)
		// Keep the original cursor until poll consumes it. Another graph's
		// dispatch can persist the collection before this graph runs.
		t.Next = now.Add(delay)
		if delay <= 0 {
			t.recover = now
		}
	case "calendar":
		if cursor.Date != "" {
			date, err := time.Parse(time.DateOnly, cursor.Date)
			if err != nil || date.Format(time.DateOnly) != cursor.Date || cursor.Date > t.calendarDate(cursor.Observed) {
				return
			}
		}
		t.lastDate, t.recover = cursor.Date, now
	case "calendar_interval":
		// At enable time an exact boundary may be due immediately. After
		// dispatch the next slot must be strictly after the observation.
		if !cursor.Next.Equal(t.nextCalendarInterval(cursor.Observed)) &&
			!cursor.Next.Equal(t.nextCalendarInterval(cursor.Observed.Add(time.Nanosecond))) {
			return
		}
		t.Next = cursor.Next
		if !t.Next.IsZero() && !t.Next.After(now) {
			t.recover = now
		}
	}
	t.observed = cursor.Observed
}

func (s *Server) saveWorkflowCheckpoints() bool {
	current := s.workflowGraphs.Current
	checkpoint := workflowCheckpoints{Schema: 1, Revision: current.Revision, Saved: current.Saved,
		Graphs: make(map[string]workflowCheckpoint)}
	for id, trigger := range s.workflowSchedule.triggers {
		if trigger.catchUp == 0 {
			continue
		}
		cursor := workflowCheckpoint{Observed: trigger.observed, Date: trigger.lastDate}
		if trigger.Kind == "interval" || trigger.Kind == "calendar_interval" {
			cursor.Next = trigger.Next
		}
		checkpoint.Graphs[id] = cursor
	}
	data, err := json.Marshal(checkpoint)
	ok := err == nil && len(data) <= workflowCheckpointLimit && writeWorkflowCheckpoints(workflowCheckpointPath(s.path), data) == nil
	state := "ready"
	if ok {
		s.workflowSchedule.checkpointHash = sha256.Sum256(data)
	} else {
		state = "unavailable"
	}
	for id := range checkpoint.Graphs {
		s.workflowSchedule.triggers[id].Checkpoint = state
	}
	return ok
}

func writeWorkflowCheckpoints(path string, data []byte) error {
	if CheckOutsideAssets(path) != nil {
		return errWorkflowCheckpoint
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	file, entry, err := openPrivateWorkflowHistoryFile(root, filepath.Base(path), workflowCheckpointLimit)
	if err == nil {
		current, statErr := root.Lstat(filepath.Base(path))
		if file.Close() != nil || statErr != nil || !sameWorkflowSetFile(entry, current) {
			return errWorkflowCheckpoint
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return errWorkflowCheckpoint
	}
	return atomicPrivateWrite(path, data)
}
