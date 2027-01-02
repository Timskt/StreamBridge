//go:build !lite && !liteweb

package virtualsource

import (
	"sync"
	"sync/atomic"
	"time"

	"streambridge/internal/status"
)

// The supervisor coalesces transport changes. The worker applies an immutable
// copy and never holds the control mutex across media I/O or a child exit.
type transport struct {
	mu      sync.Mutex
	plan    program
	desired playbackRequest
	wake    chan struct{}
	access  programControl
	rate    *programRate
}

type playbackRequest struct {
	revision uint64
	epoch    uint64 // explicit navigation starts a new occurrence, even at the same cursor
	pending  bool
	paused   bool
	backup   string
	at       time.Duration
	insert   *insertion
	airtime  *airtime // worker-only, never retained by transport.desired
}

// A temporary item owns only a cursor, never a second worker or decoder. The
// original request retains the main clock and the pause state to restore.
type insertion struct {
	item     programItem
	position atomic.Int64
}

func (request playbackRequest) held() bool {
	return request.paused || request.backup != "" || request.insert != nil
}

func (s *Source) setProgram(p program) {
	s.control.mu.Lock()
	s.control.plan = p
	s.control.mu.Unlock()
}

func (s *Source) beginPlayback() playbackRequest {
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	// Consume the latest intent, including any additional requests that came
	// in while a superseded child was shutting down.
	select {
	case <-s.control.wake:
	default:
	}
	return s.control.desired
}

func (s *Source) acknowledgePlayback(revision uint64) {
	s.control.mu.Lock()
	if s.control.desired.revision == revision {
		s.control.desired.pending = false
	}
	s.control.mu.Unlock()
}

func (s *Source) releaseExpiredPause(request *playbackRequest) {
	if !request.paused {
		return
	}
	request.paused = false
	s.control.mu.Lock()
	if s.control.desired.revision == request.revision && s.control.desired.paused {
		s.control.desired.paused = false
		s.control.access.invalidate()
	}
	s.control.mu.Unlock()
}

// Completion can race a new operator command. Never restore an old cursor
// over a later jump, backup or cancellation.
func (s *Source) finishInsertion(request *playbackRequest) {
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	current := &s.control.desired
	if current.revision == request.revision && current.insert != nil && current.insert == request.insert {
		current.insert, current.pending = nil, true
		s.control.access.invalidate()
	}
	request.insert, request.pending = nil, true
}

// Program state is already serialized by control.mu. A pending command takes
// precedence over samples still arriving from the previous encoder.
func (s *Source) currentPosition() time.Duration {
	if request := s.control.desired; request.pending || request.held() {
		return request.at
	}
	return time.Duration(s.programPosition.Load())
}

func (s *Source) programStatus(op ProgramOperator) status.VirtualProgram {
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	return s.programStatusLocked(op, time.Now())
}

func (s *Source) programStatusLocked(op ProgramOperator, now time.Time) status.VirtualProgram {
	p, desired := s.control.plan, s.control.desired
	result := status.VirtualProgram{
		Clock: s.spec.Clock, LiveSource: s.inputs.current(), VideoMode: s.spec.VideoMode, VideoCodec: s.spec.VideoCodec,
		CopyStarts:   s.copyStarts.Load(),
		SkippedItems: s.skipped.Load(), EncoderPID: s.PID(), EncoderStarts: s.Starts(),
		LastAirtime: s.lastAirtime.Load(),
		Paused:      desired.paused, Backup: desired.backup != "", AutoBackup: s.autoBackup.Load(), Pending: desired.pending,
	}
	if result.VideoCodec == "" {
		result.VideoCodec = "h264"
	}
	if s.viewers == nil && !s.private {
		s.control.access.describe(&result, op, now)
	}
	if s.conditions != nil {
		snapshot := s.conditions.current.Load()
		for i, item := range s.spec.Playlist {
			if !item.Disabled && item.Condition != nil && !now.Before(snapshot.until[i]) {
				result.ConditionBlocked = append(result.ConditionBlocked, i+1)
			}
		}
	}
	if len(p.items) == 0 {
		return result
	}
	absolute := s.currentPosition()
	p, at := p.atRound(absolute, s.spec.EndAction == "loop")
	p.fillStatus(&result, at, s.spec.EndAction, now, s.control.rate, p.occurrence(absolute, at, desired.epoch))
	s.control.rate.describe(&result, p, now)
	if insert := desired.insert; insert != nil {
		result.Inserting = true
		result.ReturnItemIndex, result.ReturnPaused = result.ItemIndex, result.Paused
		result.Paused = false
		result.PositionMS = at.Milliseconds()
		result.ItemIndex = insert.item.index + 1
		result.ItemDurationMS = insert.item.length.Milliseconds()
		result.ItemPositionMS = time.Duration(insert.position.Load()).Milliseconds()
	}
	return result
}

func (p program) fillStatus(result *status.VirtualProgram, at time.Duration, endAction string, now time.Time, rate *programRate, occurrence programOccurrence) {
	pos := p.position(at)
	if p.restricted() {
		eligible := p.availability(now, rate, programOccurrence{})
		count := eligible.count()
		result.EligibleItems = &count
		if !eligible.next.IsZero() {
			result.NextChangeAt = eligible.next.Format(time.RFC3339Nano)
		}
		current := occurrence.index != 0 && rate != nil && rate.current == occurrence && pos.item.window.ActiveAt(now) && p.conditions.permits(pos.item, now)
		if !eligible.has(pos.item) && !current {
			if eligible.items == 0 || !pos.ended || endAction != "hold" {
				result.CycleMS = p.cycle.Milliseconds()
				if pos.ended && endAction == "source" {
					result.PositionMS = at.Milliseconds()
				}
				return
			}
			pos = p.eligibleLast(eligible)
		}
	}
	if !pos.ended || endAction != "source" {
		result.ItemIndex = pos.item.index + 1
	}
	if !p.permanent {
		result.CycleMS = p.cycle.Milliseconds()
		result.PositionMS = at.Milliseconds()
		result.ItemDurationMS = pos.item.length.Milliseconds()
		result.ItemPositionMS = pos.offset.Milliseconds()
	}
}

// Command changes only the shared program, without replacing the channel's
// fanout, protocol sessions or configuration. It performs no filesystem work.
func (s *Source) Command(command ProgramCommand) (ProgramResult, error) {
	if s.viewers != nil || s.private || s.config.Disabled {
		return ProgramResult{}, ErrProgramUnavailable
	}
	if command.Action != "jump" && command.Action != "insert" && command.ItemIndex != 0 ||
		command.Action != "backup" && command.BackupFile != "" || (command.Action == "seek") != (command.PositionMS != nil) {
		return ProgramResult{}, ErrProgramCommand
	}
	if command.Action == "backup" {
		var err error
		command.BackupFile, err = ProgramBackupFile(s.spec, command.BackupFile)
		if err != nil {
			return ProgramResult{}, err
		}
	}
	s.control.mu.Lock()
	defer s.control.mu.Unlock()
	now := time.Now()
	if err := s.control.access.authorize(command, now); err != nil {
		return ProgramResult{}, err
	}
	if !command.leaseOnly() {
		if err := s.applyPlaybackCommandLocked(command, now); err != nil {
			return ProgramResult{}, err
		}
	}
	return s.commitControl(command, now), nil
}

func (s *Source) applyPlaybackCommandLocked(command ProgramCommand, now time.Time) error {
	if (s.spec.VideoMode == "copy" || s.spec.Signal != "") && command.Action != "restart" {
		return ErrProgramUnavailable
	}
	p := s.control.plan
	// Generated signals and a fallback camera after a failed asset probe
	// have no seekable plan. A restart can rebuild the signal or re-probe.
	restartWithoutPlan := command.Action == "restart" && (s.spec.Signal != "" || s.spec.EndAction == "source") && s.state.Load() == streaming
	if !s.output.Active() || len(p.items) == 0 && !restartWithoutPlan {
		return ErrProgramUnavailable
	}
	next := s.control.desired
	next.at = s.currentPosition()
	if next.insert != nil {
		switch command.Action {
		case "pause", "resume", "next", "previous", "insert":
			return ErrProgramUnavailable
		}
	}
	switch command.Action {
	case "insert":
		if next.backup != "" || len(s.spec.Playlist) == 0 {
			return ErrProgramUnavailable
		}
		for _, entry := range p.items {
			if entry.index+1 == command.ItemIndex && entry.window.ActiveAt(now) && p.conditions.permits(entry, now) && s.control.rate.wait(entry, now).IsZero() {
				next.insert = &insertion{item: entry}
				break
			}
		}
		if next.insert == nil {
			return ErrProgramCommand
		}
	case "cancel_insert":
		if next.insert == nil {
			return ErrProgramUnavailable
		}
		next.insert = nil
	case "pause":
		if next.backup != "" || s.autoBackup.Load() || s.state.Load() == ended || s.state.Load() == scheduled {
			return ErrProgramUnavailable
		}
		current, phase := p.atRound(next.at, s.spec.EndAction == "loop")
		position := current.position(phase)
		// A shared live input has no seekable last picture. Never restart it
		// under a frozen program clock while reporting a paused channel.
		if position.item.item.Source != "" || position.ended && s.spec.EndAction == "source" || !position.item.window.ActiveAt(now) || !p.conditions.permits(position.item, now) {
			return ErrProgramUnavailable
		}
		if next.paused {
			return nil
		}
		next.paused = true
	case "resume":
		if !next.paused || next.backup != "" {
			return ErrProgramUnavailable
		}
		next.paused = false
	case "backup":
		if next.backup == command.BackupFile {
			return nil
		}
		next.insert, next.backup = nil, command.BackupFile
	case "restore":
		if next.backup == "" {
			return ErrProgramUnavailable
		}
		next.backup = ""
	case "restart", "jump", "previous", "next", "seek":
		target, ok := p.destination(command, next.at, s.spec.EndAction == "loop", p.availability(now, s.control.rate, programOccurrence{}))
		if !ok {
			return ErrProgramCommand
		}
		next.at, next.paused, next.backup, next.insert = target, false, "", nil
		next.epoch++
	default:
		return ErrProgramCommand
	}
	next.revision++
	next.pending = true
	s.control.desired = next
	select {
	case s.control.wake <- struct{}{}:
	default:
	}
	return nil
}

// Jump uses the original configuration index. Previous and next operate on
// actual occurrences in play order, skipping a slot's consecutive repeats.
func (p program) destination(command ProgramCommand, at time.Duration, loop bool, eligible availability) (time.Duration, bool) {
	if p.restricted() {
		if eligible.items == 0 {
			return 0, false
		}
		if command.Action == "restart" {
			return p.eligibleFrom(0, loop, eligible)
		}
		if command.Action == "previous" {
			return p.eligiblePrevious(at, loop, eligible)
		}
	}
	if command.Action == "restart" {
		return 0, true
	}
	p, phase := p.atRound(at, loop)
	base := time.Duration(0)
	if loop {
		base = at - phase
	}
	if command.Action == "seek" {
		if p.permanent || command.PositionMS == nil || *command.PositionMS < 0 || *command.PositionMS >= p.cycle.Milliseconds() {
			return 0, false
		}
		point := time.Duration(*command.PositionMS) * time.Millisecond
		if p.restricted() && !eligible.has(p.position(point).item) {
			return 0, false
		}
		return base + point, true
	}
	if command.Action == "jump" {
		for i := range p.slots() {
			if p.slot(i).index+1 == command.ItemIndex && (!p.restricted() || eligible.has(p.slot(i))) {
				return base + p.slotStart(i), true
			}
		}
		return 0, false
	}
	index := p.slotAt(phase)
	if command.Action == "previous" {
		if index > 0 {
			return base + p.slotStart(index-1), true
		}
		if base > 0 {
			base -= p.cycle
			p = p.forRound(int64(base / p.cycle))
		}
		return base + p.slotStart(p.slots()-1), true
	}
	dst := base + p.slotStart(index+1)
	if p.restricted() {
		if available, ok := p.eligibleFrom(dst, loop, eligible); ok {
			return available, true
		}
		return p.eligibleFrom(0, loop, eligible)
	}
	if index+1 == p.slots() && !loop {
		return 0, true
	}
	return dst, true
}
