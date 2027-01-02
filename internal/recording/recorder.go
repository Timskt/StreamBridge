// Package recording writes local MPEG program-stream loop and event recordings.
//go:build !lite && !liteweb

package recording

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/media"
)

var (
	ErrTriggerQueueFull = errors.New("recording trigger queue is full")
	ErrRecorderClosed   = errors.New("recorder is closed")
)

// Config bounds both the in-memory event pre-roll and all recordings in the
// destination directory. Loop recording is enabled when SegmentDuration is
// positive. Event recording is enabled when EventPostDuration is positive.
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

// Stats reports bounded-buffer behavior and completed output. LastError is the
// most recent asynchronous failure. DroppedErrors counts notifications that
// could not fit in the bounded Errors channel.
type Stats struct {
	RingBytes      int64
	BytesOnDisk    int64
	LoopSegments   uint64
	EventFiles     uint64
	RingOverflows  uint64
	QueueOverflows uint64
	FailedSegments uint64
	FailedEvents   uint64
	ErrorCount     uint64
	DroppedErrors  uint64
	LastError      string
}

type Recorder struct {
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	triggers  chan time.Time
	errors    chan error
	input     *media.Fanout
	cfg       Config
	lock      *directoryLock
	directory os.FileInfo

	statsMu sync.Mutex
	stats   Stats

	errorCount    atomic.Uint64
	droppedErrors atomic.Uint64
}

type chunk struct {
	at       time.Time
	keyframe bool
	data     []byte
}

type eventWriter struct {
	file *openFile
}

// Reservation is owned by the configuration transaction until Activate.
// A reserved subscriber counts towards capacity but consumes no media.
type Reservation struct {
	Recorder *Recorder
	sub      media.Subscriber
}

// Start reserves one encoded-access-unit subscriber and starts the recorder.
// The caller owns Close. Files are created with mode 0600 under a directory
// restricted to the current account.
func Start(parent context.Context, input *media.Fanout, cfg Config) (*Recorder, error) {
	pending, err := Prepare(parent, input, cfg)
	if err != nil {
		return nil, err
	}
	if err := pending.Recover(); err != nil {
		pending.Cancel()
		return nil, err
	}
	pending.Activate()
	return pending.Recorder, nil
}

// Prepare acquires the directory and capacity without pruning files or
// pulling a camera. The owner must either Cancel or Recover then Activate.
func Prepare(parent context.Context, input *media.Fanout, cfg Config) (*Reservation, error) {
	if parent == nil || input == nil {
		return nil, errors.New("recording requires a context and media input")
	}
	if err := validate(cfg); err != nil {
		return nil, err
	}
	dir, err := prepareDirectory(cfg.Directory)
	if err != nil {
		return nil, err
	}
	cfg.Directory = dir
	lock, err := acquireDirectoryLock(dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		lock.Close()
		return nil, errors.New("recording directory changed during startup")
	}
	directory, err := root.Stat(".")
	_ = root.Close()
	if err != nil {
		lock.Close()
		return nil, errors.New("recording directory changed during startup")
	}
	if _, err := scanDirectory(dir); err != nil {
		lock.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	sub, ok := input.ReserveUnits(ctx)
	if !ok {
		cancel()
		lock.Close()
		return nil, errors.New("recording media session limit reached")
	}
	r := &Recorder{
		ctx: ctx, cancel: cancel, done: make(chan struct{}), triggers: make(chan time.Time, 16),
		errors: make(chan error, 16), input: input, cfg: cfg, lock: lock, directory: directory,
	}
	return &Reservation{Recorder: r, sub: sub}, nil
}

// Recover runs crash recovery only once all inputs and routes passed preflight.
func (p *Reservation) Recover() error {
	r := p.Recorder
	if err := r.ctx.Err(); err != nil {
		return err
	}
	current, err := os.Lstat(r.cfg.Directory)
	if err != nil || !os.SameFile(current, r.directory) {
		return errors.New("recording directory changed during startup")
	}
	used, _, err := pruneDirectory(r.cfg.Directory, r.cfg, time.Now())
	if err != nil {
		return err
	}
	r.stats.BytesOnDisk = used
	return nil
}

// Activate transfers ownership to the running recorder. Its Close method
// joins the worker and releases the directory lock and subscription.
func (p *Reservation) Activate() {
	p.sub.Start()
	go p.Recorder.run(p.sub)
}

func (p *Reservation) Cancel() {
	p.Recorder.cancel()
	p.sub.Stop()
	p.Recorder.lock.Close()
}

func validate(cfg Config) error {
	if !filepath.IsAbs(cfg.Directory) || filepath.Clean(cfg.Directory) != cfg.Directory {
		return errors.New("recording directory must be an absolute clean path")
	}
	if cfg.SegmentDuration < 0 || cfg.PreEventDuration < 0 || cfg.EventPostDuration < 0 || cfg.RetainFor < 0 {
		return errors.New("recording durations cannot be negative")
	}
	if cfg.SegmentDuration == 0 && cfg.EventPostDuration == 0 {
		return errors.New("loop or event recording must be enabled")
	}
	if cfg.EventPostDuration > 0 && (cfg.RingBytes < 1 || cfg.RingBytes > 1<<30 || cfg.PreEventDuration > 24*time.Hour) {
		return errors.New("event recording requires a 1 byte-1 GiB ring and at most 24 hours of pre-event time")
	}
	if cfg.RingBytes < 0 || cfg.RingBytes > 1<<30 {
		return errors.New("recording ring_bytes must be 0-1 GiB")
	}
	if cfg.MaxBytes < 1<<20 || cfg.MaxBytes > 1<<50 {
		return errors.New("recording max_bytes must be between 1 MiB and 1 PiB")
	}
	if cfg.MaxFiles < 1 || cfg.MaxFiles > 100000 {
		return errors.New("recording max_files must be 1-100000")
	}
	if cfg.SegmentDuration > 0 && cfg.EventPostDuration > 0 && cfg.MaxFiles < 2 {
		return errors.New("loop and event recording together require max_files of at least 2")
	}
	return nil
}

func prepareDirectory(path string) (string, error) {
	if err := os.MkdirAll(path, 0700); err != nil {
		return "", fmt.Errorf("create recording directory: %w", err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("inspect recording directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", errors.New("recording directory must be a real directory, not a symlink")
	}
	if err := os.Chmod(path, 0700); err != nil {
		return "", fmt.Errorf("restrict recording directory permissions: %w", err)
	}
	return filepath.Clean(path), nil
}

// Trigger schedules one event capture. Repeated triggers while an event is
// active extend its post-event deadline. A full queue is returned to the caller.
func (r *Recorder) Trigger() error {
	if r == nil {
		return ErrRecorderClosed
	}
	if r.cfg.EventPostDuration == 0 {
		return errors.New("event recording is disabled")
	}
	select {
	case <-r.ctx.Done():
		return ErrRecorderClosed
	case r.triggers <- time.Now():
		return nil
	default:
		return ErrTriggerQueueFull
	}
}

func (r *Recorder) Errors() <-chan error {
	if r == nil {
		return nil
	}
	return r.errors
}

func (r *Recorder) Stats() Stats {
	if r == nil {
		return Stats{}
	}
	r.statsMu.Lock()
	defer r.statsMu.Unlock()
	stats := r.stats
	stats.ErrorCount = r.errorCount.Load()
	stats.DroppedErrors = r.droppedErrors.Load()
	return stats
}

// Close stops recording, finalizes open PS files and releases the fanout
// subscriber. It is safe to call more than once.
func (r *Recorder) Close() {
	if r == nil {
		return
	}
	r.cancel()
	<-r.done
}

func (r *Recorder) report(err error) {
	if err == nil {
		return
	}
	r.errorCount.Add(1)
	r.statsMu.Lock()
	r.stats.LastError = err.Error()
	r.statsMu.Unlock()
	select {
	case r.errors <- err:
	default:
		r.droppedErrors.Add(1)
	}
}

func (r *Recorder) setRingBytes(value int64) {
	r.statsMu.Lock()
	r.stats.RingBytes = value
	r.statsMu.Unlock()
}

func (r *Recorder) setDiskBytes(value int64) {
	r.statsMu.Lock()
	r.stats.BytesOnDisk = value
	r.statsMu.Unlock()
}

func (r *Recorder) increment(counter *uint64) {
	r.statsMu.Lock()
	*counter++
	r.statsMu.Unlock()
}

func (r *Recorder) run(sub media.Subscriber) {
	defer close(r.done)
	defer close(r.errors)
	defer sub.Stop()
	defer r.lock.Close()
	state, err := newRunState(r)
	if err != nil {
		r.report(err)
		return
	}
	defer state.close()
	var timer *time.Timer
	var armed time.Time
	var timerC <-chan time.Time
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	// Merge the two bounded queues by arrival time. Disk I/O may have
	// blocked past a deadline while both frames and extensions accumulated.
	// Only expire on the wall clock when neither queue has work.
	var trigger time.Time
	var frame media.PSFrame
	var haveFrame bool
	for {
		if r.ctx.Err() != nil {
			if haveFrame {
				frame.Release()
			}
			return
		}
		if !haveFrame {
			select {
			case frame, haveFrame = <-sub.C:
				if !haveFrame {
					return
				}
			default:
			}
		}
		if trigger.IsZero() {
			select {
			case trigger = <-r.triggers:
			default:
			}
		}
		if !haveFrame && trigger.IsZero() {
			// Loop-only recording never needs a timer. During an event only
			// arm it on start or extension, not for every audio/video packet.
			if state.event == nil && !state.eventPending {
				if timerC != nil {
					timer.Stop()
					timerC = nil
				}
			} else if timerC == nil || !armed.Equal(state.eventDeadline) {
				armed = state.eventDeadline
				if timer == nil {
					timer = time.NewTimer(time.Until(armed))
				} else {
					timer.Reset(time.Until(armed))
				}
				timerC = timer.C
			}
			select {
			case <-r.ctx.Done():
				return
			case trigger = <-r.triggers:
			case frame, haveFrame = <-sub.C:
				if !haveFrame {
					return
				}
			case <-timerC:
				timerC = nil
				// A timer can win select against a queued pre-deadline frame.
				if len(sub.C) == 0 && len(r.triggers) == 0 {
					state.expireEvent(time.Now())
				}
			}
			continue
		}
		if !trigger.IsZero() && (!haveFrame || frame.Unit == nil || frame.Unit.Received.After(trigger)) {
			state.expireEvent(trigger)
			state.trigger(trigger)
			trigger = time.Time{}
			continue
		}
		haveFrame = false
		state.push(sub, frame, time.Now())
		frame.Release()
	}
}

func (r *Recorder) addDiskBytes(delta int64) {
	r.statsMu.Lock()
	r.stats.BytesOnDisk += delta
	if r.stats.BytesOnDisk < 0 {
		r.stats.BytesOnDisk = 0
	}
	r.statsMu.Unlock()
}

func (r *Recorder) countFinished(kind string) {
	r.statsMu.Lock()
	if kind == "loop" {
		r.stats.LoopSegments++
	} else {
		r.stats.EventFiles++
	}
	r.statsMu.Unlock()
}
