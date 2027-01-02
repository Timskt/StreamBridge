package update

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestScheduledTaskOutputLimit(t *testing.T) {
	// LimitReader hides WriterTo, so io.Copy would use a promoted ReadFrom.
	input := strings.NewReader(strings.Repeat("a", maxTaskOutput+1))
	var output boundedTaskOutput
	n, err := io.Copy(&output, io.LimitReader(input, maxTaskOutput+1))
	if err == nil || n != maxTaskOutput || output.buffer.Len() != maxTaskOutput {
		t.Fatalf("copy wrote %d bytes with %d buffered, error %v", n, output.buffer.Len(), err)
	}
}

func TestScheduledTaskName(t *testing.T) {
	for _, input := range []string{"task:\\StreamBridge", "task:\\Video Operations\\Gate-2", "task:\\视频运维\\流桥 2", "task:\\" + strings.Repeat("流", 190)} {
		path, ok := scheduledTaskName(input)
		if !ok || path != strings.TrimPrefix(input, "task:") {
			t.Errorf("scheduled task name rejected: %s", input)
		}
	}
	for _, input := range []string{"StreamBridge", "task:", "task:StreamBridge", "task:/StreamBridge", "task:\\", "task:\\a\\..\\b", "task:\\a\\\\b", "task:\\test;exit", "task:\\test ", "task:\\" + strings.Repeat("a", 240)} {
		if _, ok := scheduledTaskName(input); ok {
			t.Errorf("invalid scheduled task name accepted: %s", input)
		}
	}
}

type fixtureTask struct {
	fixtureService
	calls              []string
	starts, stopChecks int
	opens, pending     int
	state              taskSnapshot
	orphan, failStart  bool
	pauseFailure       pauseFailure
}

type pauseFailure uint8

const (
	pauseLostBeforeWrite pauseFailure = iota + 1
	pauseLostAfterWrite
)

func readyTask() *fixtureTask {
	return &fixtureTask{state: taskSnapshot{Enabled: true, State: taskRunning, Engines: []uint32{42}, Revision: "generation-A"}}
}

func (f *fixtureTask) query(ctx context.Context) (taskSnapshot, error) { return f.state, ctx.Err() }

func (f *fixtureTask) checkGateway(ctx context.Context, _ taskSnapshot, exe, diagnostics string) error {
	if f.exe != exe || f.path != diagnostics {
		return errors.New("unexpected executable or diagnostics")
	}
	f.opens++
	return ctx.Err()
}

func (f *fixtureTask) gatewayStopped(ctx context.Context, exe string) (bool, error) {
	if f.exe != exe {
		return false, errors.New("unexpected executable")
	}
	f.stopChecks++
	if f.pending > 0 {
		f.pending--
		return false, ctx.Err()
	}
	return !f.orphan, ctx.Err()
}

func (f *fixtureTask) change(ctx context.Context, command, revision string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if revision != f.state.Revision {
		return errors.New("unexpected revision")
	}
	f.calls = append(f.calls, command)
	switch command {
	case "pause":
		if !f.state.Enabled {
			return errors.New("task is already paused")
		}
		if f.pauseFailure == pauseLostBeforeWrite {
			return errors.Join(errTaskPauseUncertain, context.DeadlineExceeded)
		}
		f.state.Enabled = false
		if f.pauseFailure == pauseLostAfterWrite {
			return errors.Join(errTaskPauseUncertain, context.DeadlineExceeded)
		}
	case "stop":
		if f.state.Enabled {
			return errors.New("task stopped before retries were paused")
		}
		f.state.Engines = nil
		f.state.State = 1
	case "resume":
		f.state.Enabled = true
	case "start":
		f.state.Enabled = true
		f.starts++
		if f.failStart && f.starts == 1 {
			return errors.New("candidate failed after task enabled")
		}
		f.state.State = taskRunning
		f.state.Engines = []uint32{42}
		if f.path != "diagnostics" {
			f.fixtureService.starts = f.starts
			time.Sleep(6 * time.Second)
			return f.writeHealth()
		}
	}
	return nil
}

func TestScheduledTaskPausesRetryAndWaitsForGatewayProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		f := readyTask()
		f.exe, f.path = "streambridge.exe", "diagnostics"
		f.pending = 2
		task := &scheduledTask{controller: f}
		if err := task.running(ctx, f.exe, f.path); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err := task.stop(ctx); err != nil {
			t.Fatal(err)
		}
		if f.stopChecks != 3 || time.Since(start) < 500*time.Millisecond || f.state.Enabled {
			t.Fatalf("replacement unblocked before gateway process exit: %d checks, %s", f.stopChecks, time.Since(start))
		}
		if err := task.start(ctx); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(f.calls, []string{"pause", "stop", "start"}) || !f.state.Enabled {
			t.Fatalf("task calls %v, enabled=%v", f.calls, f.state.Enabled)
		}
	})
}

func TestScheduledTaskPreservesManualStopAndDefinitionChanges(t *testing.T) {
	for _, mutation := range []struct {
		name   string
		inject func(*fixtureTask)
	}{
		{"manually disabled", func(f *fixtureTask) { f.state.Enabled = false }},
		{"modified definition", func(f *fixtureTask) { f.state.Revision = "generation-B" }},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			f := readyTask()
			task := &scheduledTask{controller: f}
			if err := task.running(t.Context(), f.exe, f.path); err != nil {
				t.Fatal(err)
			}
			mutation.inject(f)
			if err := task.stop(t.Context()); err == nil {
				t.Fatal("approved unverified stop")
			}
			if err := task.start(t.Context()); err == nil {
				t.Fatal("overrode operator stop or definition change")
			}
			if len(f.calls) != 0 {
				t.Fatalf("mutated changed task: %v", f.calls)
			}
		})
	}
}

func TestScheduledTaskRecoversAfterUncertainPause(t *testing.T) {
	for _, tc := range []struct {
		name        string
		failure     pauseFailure
		newRevision bool
		wantCalls   []string
	}{
		{"no change", pauseLostBeforeWrite, false, []string{"pause"}},
		{"pause took effect", pauseLostAfterWrite, false, []string{"pause", "start"}},
		{"definition edited", pauseLostAfterWrite, true, []string{"pause"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := readyTask()
			f.exe, f.path = "streambridge.exe", "diagnostics"
			f.pauseFailure = tc.failure
			task := &scheduledTask{controller: f}
			if err := task.running(t.Context(), f.exe, f.path); err != nil {
				t.Fatal(err)
			}
			if err := task.stop(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("stop should prevent replacement on uncertain pause: %v", err)
			}
			if tc.newRevision {
				f.state.Revision = "generation-B"
			}
			if err := task.start(t.Context()); (err != nil) != tc.newRevision {
				t.Fatalf("restart error = %v", err)
			}
			if !slices.Equal(f.calls, tc.wantCalls) || f.state.Enabled == tc.newRevision {
				t.Fatalf("task calls %v, enabled=%v", f.calls, f.state.Enabled)
			}
		})
	}
}

func TestScheduledTaskOrphanDoesNotPermitSwapOrDuplicateProcess(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := readyTask()
		f.orphan = true
		task := &scheduledTask{controller: f}
		if err := task.running(t.Context(), f.exe, f.path); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := task.stop(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("orphan stop returned %v", err)
		}
		if err := task.start(t.Context()); err == nil {
			t.Fatal("started a duplicate gateway while child still running")
		}
		if !slices.Equal(f.calls, []string{"pause", "stop", "resume"}) || !f.state.Enabled {
			t.Fatalf("task calls %v, enabled=%v", f.calls, f.state.Enabled)
		}
	})
}

func TestScheduledTaskCandidateFailureRestoresPreviousExecutable(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		f := readyTask()
		f.exe, f.path = filepath.Join(dir, "streambridge.exe"), filepath.Join(dir, "diagnostics.json")
		for path, contents := range map[string]string{f.exe: "old", f.exe + ".previous": "prior"} {
			if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Mkdir(f.exe+".update", 0700); err != nil {
			t.Fatal(err)
		}
		candidate := filepath.Join(f.exe+".update", "candidate.exe")
		if err := os.WriteFile(candidate, []byte("new"), 0600); err != nil {
			t.Fatal(err)
		}
		before, err := digest(f.exe)
		if err != nil {
			t.Fatal(err)
		}
		after, err := digest(candidate)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.writeHealth(); err != nil {
			t.Fatal(err)
		}
		f.failStart = true
		guard := ServiceCheck{DiagnosticsFile: f.path, Window: 5 * time.Second, Timeout: 20 * time.Second,
			RequireVideo: true, exe: f.exe, service: &scheduledTask{controller: f}}
		err = guard.install(t.Context(), f.exe, candidate, before, after)
		if err == nil || !strings.Contains(err.Error(), "restored previous executable and verified service health") {
			t.Fatalf("expected recovery, got %v", err)
		}
		current, err := os.ReadFile(f.exe)
		if err != nil || string(current) != "old" {
			t.Fatalf("restored executable %q, %v", current, err)
		}
		backup, err := os.ReadFile(f.exe + ".previous")
		if err != nil || string(backup) != "new" {
			t.Fatalf("retained failed candidate %q, %v", backup, err)
		}
		if !slices.Equal(f.calls, []string{"pause", "stop", "start", "pause", "stop", "start"}) || f.opens != 2 {
			t.Fatalf("task calls %v, checks=%d", f.calls, f.opens)
		}
	})
}
