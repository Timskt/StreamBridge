//go:build lite || liteweb

package recording

import (
	"context"
	"errors"
	"os"
	"time"

	"streambridge/internal/media"
)

var (
	ErrTriggerQueueFull = errors.New("recording trigger queue is full")
	ErrRecorderClosed   = errors.New("recorder is closed")
)

type Config struct {
	Directory         string
	SegmentDuration   time.Duration
	PreEventDuration  time.Duration
	EventPostDuration time.Duration
	RingBytes         int64
	MaxBytes          int64
	MaxFiles          int
	RetainFor         time.Duration
}

type Stats struct {
	RingBytes, BytesOnDisk                                  int64
	LoopSegments, EventFiles, RingOverflows, QueueOverflows uint64
	FailedSegments, FailedEvents, ErrorCount, DroppedErrors uint64
	LastError                                               string
}

type Recorder struct{}

type Reservation struct{ Recorder *Recorder }

func Prepare(context.Context, *media.Fanout, Config) (*Reservation, error) {
	return nil, errors.New("recording requires the standard edition of StreamBridge")
}

func (*Reservation) Recover() error { return ErrRecordingUnavailable }
func (*Reservation) Activate()      {}
func (*Reservation) Cancel()        {}

func Start(context.Context, *media.Fanout, Config) (*Recorder, error) {
	return nil, errors.New("recording requires the standard edition of StreamBridge")
}

func (*Recorder) Trigger() error {
	return errors.New("recording requires the standard edition of StreamBridge")
}
func (*Recorder) Errors() <-chan error { return nil }
func (*Recorder) Stats() Stats         { return Stats{} }
func (*Recorder) Close()               {}

func (*Recorder) ListCompleted(context.Context, string, int) (CatalogPage, error) {
	return CatalogPage{}, ErrRecordingUnavailable
}

func (*Recorder) OpenCompleted(string) (*os.File, File, error) {
	return nil, File{}, ErrRecordingUnavailable
}
