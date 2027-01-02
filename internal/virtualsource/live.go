//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"errors"
	"os"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/media"
)

var (
	errLiveUnavailable  = errors.New("virtual program input unavailable")
	errLiveItemComplete = errors.New("virtual program input finished")
)

// One live playlist entry, including recovery, owns the existing channel
// worker. Count pictures on air, including the maintenance slate. Waiting for
// a missing camera must not block later entries indefinitely.
type liveProgram struct {
	source   *Source
	catalog  *assets.Catalog
	path     string
	muxer    *media.ProgramMuxer
	part     encodingPart
	pictures int64
	total    int64 // zero for end_action: source
	slate    []media.AccessUnit
	black    bool
}

func (l *liveProgram) play(ctx context.Context) error {
	s := l.source
	// The worker already aligned both ends to the output frame grid.
	// Undo the integer nanosecond truncation at those two boundaries.
	l.total = frameCount(l.part.length, s.spec.FPS)
	for ctx.Err() == nil {
		err := l.attempt(ctx)
		if ctx.Err() != nil || errors.Is(err, errProgramWindowChanged) {
			return err
		}
		if errors.Is(err, errLiveItemComplete) || l.total > 0 && l.pictures >= l.total {
			return nil
		}
		// Never publish an unfiltered alternative. A missing, stalled or
		// incompatible feed holds a safe, bounded GOP before re-admission.
		if !errors.Is(err, errLiveInputChanged) {
			s.retries.Add(1)
			if err := l.standby(ctx, true); err != nil {
				if errors.Is(err, errLiveItemComplete) {
					return nil
				}
				return err
			}
		}
	}
	return ctx.Err()
}

func (l *liveProgram) attempt(parent context.Context) error {
	s := l.source
	ctx, feed, unbind := s.inputs.bind(parent, l.part.item.Source, l.part.item.Filter)
	defer unbind()
	if feed == nil {
		// Keep this binding while showing the safe slate. SetInputs wakes it
		// as soon as the selected rendition becomes available again.
		s.retries.Add(1)
		err := l.standby(ctx, false)
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	}
	sub, ok := feed.SubscribeUnits(ctx)
	if !ok {
		return errLiveUnavailable
	}
	defer sub.Stop()
	feed.RequestKeyframe()
	if l.pictures == 0 && !l.part.continuation {
		s.state.Store(waitingKeyframe)
	}
	first, err := l.awaitPicture(ctx, sub)
	if err != nil {
		return err
	}
	child, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	unlink, ok := feed.LinkGeneration(first.generation, s.output, func() { cancel(errLiveInputChanged) })
	if !ok {
		return errLiveInputChanged
	}
	defer unlink()
	return l.encodeInput(child, cancel, feed, sub, first)
}

type livePicture struct {
	unit       media.AccessUnit
	generation uint32
}

// Keep the subscription open through a long GOP. A temporary slate stops as
// soon as a complete picture arrives. The waiter takes a copy of the AU
// metadata before Frames releases it, retaining only immutable codec data.
func (l *liveProgram) awaitPicture(ctx context.Context, sub media.Subscriber) (livePicture, error) {
	const initialWait = 350 * time.Millisecond
	// During a normal file-to-camera cut a healthy fixed-GOP encoder may
	// already be partway through a GOP. Let advancing video in the first
	// window restart the idle timer, bounded by two windows. Never prolong
	// a revoked picture, a configured backup, or recovery after a flush.
	s := l.source
	handoff := l.part.continuation && s.plainFileOnAir && s.spec.BackupFile == "" &&
		l.part.window == nil && l.part.item.Condition == nil && l.part.item.RateLimit == nil
	s.plainFileOnAir = false
	deadline := time.Now().Add(initialWait)
	timer := time.NewTimer(initialWait)
	defer timer.Stop()
	wait, cancel := context.WithCancel(ctx)
	defer cancel()
	ready := make(chan livePicture, 1)
	go func() {
		var picture livePicture
		var previousDTS int64
		var seen bool
		for frame := range sub.Frames(wait) {
			u := frame.Unit
			if u == nil || !u.IsVideo() {
				continue
			}
			if u.DecodableKeyframe() && !u.Placeholder {
				picture = livePicture{*u, frame.Generation()}
				break
			}
			if handoff {
				if u.Placeholder || u.Discontinuity || frame.RecoveryRequired || seen && u.DTS90k <= previousDTS {
					handoff = false
					timer.Reset(time.Until(deadline))
				} else if seen && time.Now().Before(deadline) {
					timer.Reset(initialWait)
				}
				previousDTS, seen = u.DTS90k, true
			}
		}
		ready <- picture
		cancel()
	}()
	var err error
	select {
	case <-wait.Done():
	case <-timer.C:
		err = l.standby(wait, false)
		cancel()
	}
	picture := <-ready
	if cause := context.Cause(ctx); cause != nil {
		return livePicture{}, cause
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return livePicture{}, err
	}
	if picture.unit.Codec == "" {
		return livePicture{}, errLiveUnavailable
	}
	return picture, nil
}

func (l *liveProgram) standby(ctx context.Context, oneCycle bool) error {
	s := l.source
	s.autoBackup.Store(true)
	defer s.autoBackup.Store(false)
	if l.slate == nil {
		var err error
		if s.spec.BackupFile != "" && l.catalog != nil {
			l.slate, err = l.backupPictures(ctx)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || l.slate == nil {
			args := arguments(s.spec, "", assets.Metadata{}, "", false, encodingPart{black: true, length: time.Second})
			l.slate, err = s.compileSignal(ctx, l.path, "", args)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return err
			}
			l.black = true
		}
	}
	output := l.newOutput(nil)
	defer output.clock.close()
	for {
		for _, picture := range l.slate {
			picture.Placeholder = true
			if err := output.write(ctx, picture); err != nil {
				return err
			}
		}
		if oneCycle {
			return nil
		}
	}
}

func (l *liveProgram) backupPictures(ctx context.Context) ([]media.AccessUnit, error) {
	directory, err := os.MkdirTemp("", "streambridge-live-asset-")
	if err != nil {
		return nil, errors.New("cannot stage virtual program backup")
	}
	defer os.RemoveAll(directory)
	name, info, err := l.catalog.StageLive(ctx, l.source.spec.BackupFile, directory)
	if err != nil {
		return nil, err
	}
	args := arguments(l.source.spec, name, info, "", false, encodingPart{length: time.Second})
	return l.source.compileSignal(ctx, l.path, directory, args)
}

// Each replacement begins with an IDR and has a fresh local time origin. The
// channel clock maps it immediately after the prior video and audio packets.
type liveOutput struct {
	program  *liveProgram
	clock    liveClock
	pictures int64
	audioAt  int64
	audio    *liveAudio
	silence  media.AccessUnit
}

func (l *liveProgram) newOutput(audio *liveAudio) *liveOutput {
	clock := liveClock{source: l.source, muxer: l.muxer, fps: l.source.spec.FPS, deadline: l.part.deadline,
		window: l.part.window, continuation: l.part.continuation || l.pictures != 0}
	return &liveOutput{program: l, clock: clock, audio: audio, silence: silentPacket(l.source.audio)}
}

func (o *liveOutput) write(ctx context.Context, picture media.AccessUnit) error {
	l := o.program
	s := l.source
	if o.pictures == 0 && !picture.DecodableKeyframe() {
		return errLiveUnavailable
	}
	fps := int64(s.spec.FPS)
	picture.PTS90k = o.pictures * 90000 / fps
	picture.DTS90k = picture.PTS90k
	if err := o.clock.accept(ctx, picture, &l.part); err != nil {
		return err
	}
	s.recordProgramPicture(l.part, l.pictures, o.pictures == 0, picture.Placeholder && l.black)
	l.pictures++
	o.pictures++
	if s.audio != "" {
		for ; o.audioAt < o.pictures*90000/fps; o.audioAt += 1800 {
			audio := o.silence
			if o.audio != nil {
				audio.Payload = o.audio.packet()
				if !l.part.transition.empty() {
					if err := l.part.transition.scaleG711(audio.Payload, audio.Codec, (l.pictures-o.pictures)*90000/fps+o.audioAt); err != nil {
						return err
					}
				}
			}
			audio.PTS90k, audio.DTS90k = o.audioAt, o.audioAt
			audio.Placeholder = picture.Placeholder
			if err := o.clock.accept(ctx, audio, nil); err != nil {
				return err
			}
		}
	}
	if l.total > 0 && l.pictures >= l.total {
		return errLiveItemComplete
	}
	return nil
}
