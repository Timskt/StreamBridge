//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"errors"
	"math/bits"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

var errProgramWindowChanged = errors.New("virtual program availability changed")

// Only scheduled starts have a computable wake delay. The sequential worker
// owns the timestamps until publication, then publishes a single immutable
// numeric snapshot. A later repeat must not overwrite the first handover.
type airtime struct {
	at, wake, admitted, selected, staged time.Time
}

func newAirtime(at time.Time) *airtime {
	now := time.Now()
	if at.IsZero() || now.Before(at) {
		return nil
	}
	return &airtime{at: at, wake: now, admitted: now}
}

func (t *airtime) picture(item int) *status.ProgramAirtime {
	now := time.Now()
	return &status.ProgramAirtime{
		At: t.at.Format(time.RFC3339Nano), ItemIndex: item,
		WakeMS: t.wake.Sub(t.at).Milliseconds(), AdmissionMS: t.admitted.Sub(t.wake).Milliseconds(),
		SelectionMS: t.selected.Sub(t.admitted).Milliseconds(), StageMS: t.staged.Sub(t.selected).Milliseconds(),
		EncodeMS: now.Sub(t.staged).Milliseconds(), TotalMS: now.Sub(t.at).Milliseconds(),
	}
}

type programWait struct {
	next    time.Time
	changed <-chan struct{}
	at      time.Duration
}

func (*programWait) Error() string { return "virtual program is outside its availability window" }

type availability struct {
	items   uint32 // original one-based configuration indexes minus one
	next    time.Time
	changed <-chan struct{}
}

func (a availability) has(item programItem) bool { return a.items&(uint32(1)<<item.index) != 0 }
func (a availability) count() int                { return bits.OnesCount32(a.items) }

func (p program) availability(now time.Time, rate *programRate, occurrence programOccurrence) availability {
	var result availability
	var snapshot *conditionSnapshot
	if p.conditions != nil {
		snapshot = p.conditions.current.Load()
		result.changed = snapshot.changed
	}
	for _, item := range p.items {
		if item.item.Condition != nil && (snapshot == nil || !now.Before(snapshot.until[item.index])) {
			continue
		}
		active, change := item.window.Change(now)
		if active && (rate == nil || occurrence.index == 0 || rate.current != occurrence || occurrence.index != item.index+1) {
			if release := rate.wait(item, now); !release.IsZero() {
				active = false
				if change.IsZero() || release.Before(change) {
					change = release
				}
			}
		}
		if active {
			result.items |= 1 << item.index
			if item.item.Condition != nil && (change.IsZero() || snapshot.until[item.index].Before(change)) {
				change = snapshot.until[item.index]
			}
		}
		if !change.IsZero() && (result.next.IsZero() || change.Before(result.next)) {
			result.next = change
		}
	}
	return result
}

// Search the rest of the current order and at most one adjacent round. Each
// round has every enabled entry even in weighted mode. No time is spent
// replaying missed occurrences or probing a file that is skipped.
func (p program) eligibleFrom(at time.Duration, loop bool, a availability) (time.Duration, bool) {
	p, phase := p.atRound(at, loop)
	if phase < p.cycle && a.has(p.position(phase).item) {
		return at, true
	}
	first := p.slotAt(phase) + 1
	for i := first; i < p.slots(); i++ {
		if a.has(p.slot(i)) {
			return at - phase + p.slotStart(i), true
		}
	}
	if loop && a.items != 0 {
		base := at - phase + p.cycle
		p = p.forRound(int64(base / p.cycle))
		for i := range p.slots() {
			if a.has(p.slot(i)) {
				return base + p.slotStart(i), true
			}
		}
	}
	return 0, false
}

func (p program) eligiblePrevious(at time.Duration, loop bool, a availability) (time.Duration, bool) {
	p, phase := p.atRound(at, loop)
	index := p.slotAt(phase)
	base := at - phase
	for i := index - 1; i >= 0; i-- {
		if a.has(p.slot(i)) {
			return base + p.slotStart(i), true
		}
	}
	if loop && base > 0 {
		base -= p.cycle
		p = p.forRound(int64(base / p.cycle))
	}
	for i := p.slots() - 1; i >= 0; i-- {
		if a.has(p.slot(i)) {
			return base + p.slotStart(i), true
		}
	}
	return 0, false
}

func (p program) eligibleLast(a availability) programPosition {
	for i := p.slots() - 1; i >= 0; i-- {
		if item := p.slot(i); a.has(item) {
			return programPosition{item: item, offset: item.length, ended: true}
		}
	}
	return programPosition{ended: true}
}

// Out-of-window playback may show the configured unrestricted backup. An
// unreadable backup is handled once per window, then the worker sleeps with
// no encoder permit, using a single IDR to replace any previous picture.
func (s *Source) waitForAvailability(ctx context.Context, catalog *assets.Catalog, executable string, muxer *media.ProgramMuxer, request playbackRequest, eligible availability, at time.Duration) error {
	wait := &programWait{next: eligible.next, at: at, changed: eligible.changed}
	if s.spec.BackupFile != "" {
		s.autoBackup.Store(true)
		err := s.encodeAsset(ctx, catalog, executable, muxer, encodingPart{
			file: s.spec.BackupFile, frozen: true, revision: request.revision, deadline: wait.next, waiting: wait.changed,
		})
		s.autoBackup.Store(false)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errProgramWindowChanged) {
			// This channel is already on air. Keep its slot across the cut
			// instead of yielding to an unrelated queued channel.
			return errProgramWindowChanged
		}
		// Retry an unreadable backup after a bounded delay only if there is
		// no subsequent eligibility change to make progress on its own.
		if wait.next.IsZero() {
			wait.next = time.Now().Add(30 * time.Second)
		}
	}
	if err := s.clearProgramPicture(ctx, catalog, executable, muxer, request.revision); err != nil {
		return err
	}
	s.acknowledgePlayback(request.revision)
	if wait.next.IsZero() && wait.changed == nil {
		return errPlaybackEnded
	}
	return wait
}

func (s *Source) clearProgramPicture(ctx context.Context, catalog *assets.Catalog, executable string, muxer *media.ProgramMuxer, revision uint64) error {
	if s.frames.Load() == 0 || s.programBlanked {
		return nil
	}
	s.output.Flush()
	return s.encodeAsset(ctx, catalog, executable, muxer, encodingPart{
		black: true, frozen: true, revision: revision, length: time.Second / time.Duration(s.spec.FPS),
	})
}

// Calendar times use wall time. Recheck long waits periodically in case the
// system's clock was adjusted while the program was off-air.
func waitForProgramTime(ctx context.Context, next time.Time, changed <-chan struct{}) bool {
	var timer *time.Timer
	var alarm <-chan time.Time
	if !next.IsZero() {
		timer = time.NewTimer(min(time.Minute, time.Until(next)))
		defer timer.Stop()
		alarm = timer.C
	}
	for {
		select {
		case <-ctx.Done():
			return false
		case <-changed:
			return true
		case <-alarm:
			if !time.Now().Before(next) {
				return true
			}
			timer.Reset(min(time.Minute, time.Until(next)))
		}
	}
}
