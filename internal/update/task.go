package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"
)

const (
	taskQueued  = 2 // TASK_STATE_QUEUED
	taskRunning = 4 // TASK_STATE_RUNNING
)

var errTaskPauseUncertain = errors.New("scheduled task pause may have taken effect")

const maxTaskOutput = 256 << 10

// Do not embed bytes.Buffer: its ReadFrom would bypass Write's size check.
type boundedTaskOutput struct{ buffer bytes.Buffer }

func (w *boundedTaskOutput) Write(p []byte) (int, error) {
	if len(p) > maxTaskOutput-w.buffer.Len() {
		return 0, errors.New("scheduled task query exceeded its output limit")
	}
	return w.buffer.Write(p)
}

type taskSnapshot struct {
	Enabled   bool
	State     int
	Engines   []uint32
	Action    string
	Arguments string
	Directory string
	Revision  string
}

type taskController interface {
	query(context.Context) (taskSnapshot, error)
	change(context.Context, string, string) error
	checkGateway(context.Context, taskSnapshot, string, string) error
	gatewayStopped(context.Context, string) (bool, error)
}

type scheduledTask struct {
	controller     taskController
	revision       string
	exe            string
	paused         bool
	pauseUncertain bool
}

func (t *scheduledTask) close() {}

func (t *scheduledTask) running(ctx context.Context, exe, diagnostics string) error {
	snapshot, err := t.controller.query(ctx)
	if err != nil {
		return err
	}
	if !snapshot.Enabled || snapshot.State != taskRunning || len(snapshot.Engines) != 1 || snapshot.Engines[0] == 0 {
		return errors.New("expected one running instance of an enabled scheduled task")
	}
	if snapshot.Revision == "" || t.revision != "" && t.revision != snapshot.Revision {
		return errors.New("scheduled task changed during upgrade")
	}
	if err := t.controller.checkGateway(ctx, snapshot, exe, diagnostics); err != nil {
		return err
	}
	t.exe, t.revision = exe, snapshot.Revision
	return nil
}

func (t *scheduledTask) stop(ctx context.Context) error {
	if t.revision == "" {
		return errors.New("scheduled task has no verified baseline")
	}
	snapshot, err := t.controller.query(ctx)
	if err != nil {
		return err
	}
	if snapshot.Revision != t.revision {
		return errors.New("scheduled task definition changed before stop")
	}
	// Disabling keeps scheduled retries and triggers from racing the swap.
	if snapshot.Enabled {
		if err := t.controller.change(ctx, "pause", t.revision); err != nil {
			t.pauseUncertain = errors.Is(err, errTaskPauseUncertain)
			return err
		}
		t.paused = true
	} else if !t.paused {
		return errors.New("scheduled task was disabled by another operator")
	}
	if err := t.controller.change(ctx, "stop", t.revision); err != nil {
		return err
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		snapshot, err := t.controller.query(ctx)
		if err != nil {
			return err
		}
		if snapshot.Enabled || snapshot.Revision != t.revision {
			return errors.New("scheduled task changed while waiting for stop")
		}
		if len(snapshot.Engines) == 0 && snapshot.State != taskQueued && snapshot.State != taskRunning {
			stopped, err := t.controller.gatewayStopped(ctx, t.exe)
			if err != nil || stopped {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("scheduled task or gateway process did not stop: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

func (t *scheduledTask) start(ctx context.Context) error {
	if !t.paused && !t.pauseUncertain {
		return errors.New("updater did not pause the scheduled task")
	}
	snapshot, err := t.controller.query(ctx)
	if err != nil {
		return err
	}
	if snapshot.Revision != t.revision {
		return errors.New("scheduled task definition changed before start")
	}
	if t.pauseUncertain {
		// The pause helper may have exited after submitting the write. Consult
		// the live task before restoring it or starting another process.
		t.pauseUncertain = false
		t.paused = !snapshot.Enabled
		if !t.paused {
			return nil
		}
	}
	// Resume and request a run under the original account and launch settings.
	// Both the start path and the rollback path use the same task revision.
	if len(snapshot.Engines) == 0 && snapshot.State != taskQueued {
		stopped, err := t.controller.gatewayStopped(ctx, t.exe)
		if err != nil || !stopped {
			// Restore automatic boot/restart policy but do not create a
			// duplicate while a launcher may have left a child behind.
			resumeErr := t.controller.change(ctx, "resume", t.revision)
			if resumeErr == nil {
				t.paused = false
			}
			return errors.Join(errors.New("cannot confirm gateway process exit before restart"), err, resumeErr)
		}
	}
	err = t.controller.change(ctx, "start", t.revision)
	if err == nil {
		t.paused = false
	}
	return err
}
