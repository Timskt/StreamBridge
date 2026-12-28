//go:build !lite && !liteweb

package filter

import (
	"os"
	"sync"
	"testing"
)

func TestProcessingSnapshotConcurrentReaders(t *testing.T) {
	processing := &Processing{}
	processing.started(os.Getpid(), true)
	processing.input.Store(17)
	processing.output.Store(12)
	processing.skipped.Store(3)

	const readers = 12
	const samples = 40
	var wait sync.WaitGroup
	for range readers {
		wait.Go(func() {
			for range samples {
				status := processing.Snapshot()
				if status.PID != os.Getpid() || status.State != "encoding" || !status.Adaptive {
					t.Errorf("unexpected processing status %+v", status)
					return
				}
				if status.InputFrames != 17 || status.OutputFrames != 12 || status.SkippedFrames != 3 {
					t.Errorf("unexpected frame counters %+v", status)
					return
				}
			}
		})
	}
	wait.Wait()
}
