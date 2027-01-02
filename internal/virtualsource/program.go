//go:build !lite && !liteweb

package virtualsource

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"streambridge/internal/assets"
	"streambridge/internal/config"
	"streambridge/internal/media"
)

// A program retains only metadata, one entry per enabled item. Repeats and
// long idle periods are resolved arithmetically, without staging ahead or
// expanding an unbounded number of play events.
type programItem struct {
	item   config.VirtualItem
	window *config.VirtualWindow
	asset  *assets.ProgramAsset
	length time.Duration
	index  int
}

type program struct {
	items      []programItem
	cycle      time.Duration
	permanent  bool
	calendar   bool
	limited    bool
	conditions *programConditions
	order      *playlistOrder
}

func (p program) restricted() bool { return p.calendar || p.limited || p.conditions != nil }

func (s *Source) program(ctx context.Context, catalog *assets.Catalog) (program, error) {
	items := s.spec.Playlist
	if len(items) == 0 {
		items = []config.VirtualItem{{File: s.spec.File, StartMS: s.spec.StartMS, DurationMS: s.spec.DurationMS, Repeat: 1}}
	}
	type inspectedAsset struct {
		metadata assets.Metadata
		asset    *assets.ProgramAsset
	}
	inspected := make(map[string]inspectedAsset, len(items))
	p := program{items: make([]programItem, 0, len(items)), conditions: s.conditions}
	for i, item := range items {
		if item.Disabled {
			continue
		}
		entry, known := inspected[item.File]
		if !known && item.File != "" && catalog != nil {
			var err error
			entry.metadata, entry.asset, err = catalog.ProbeProgramAsset(ctx, item.File)
			if ctx.Err() != nil {
				return program{}, ctx.Err()
			}
			if err != nil {
				// Cache a failed probe as well. A broken file used throughout
				// one playlist should cost a single probe, not 32 timeouts.
				entry = inspectedAsset{}
			}
			inspected[item.File] = entry
		}
		info := entry.metadata
		if info.Kind == "image" && item.DurationMS == 0 && len(s.spec.Playlist) == 0 {
			p.permanent = true
			item.DurationMS = 1000
		}
		length, err := itemLength(item, info, s.spec.FPS)
		if err != nil {
			s.skipped.Add(1)
			continue
		}
		window, err := item.CompileWindow()
		if err != nil {
			return program{}, err
		}
		p.calendar = p.calendar || window != nil
		p.limited = p.limited || item.RateLimit != nil
		p.items = append(p.items, programItem{item: item, index: i, length: length, window: window, asset: entry.asset})
		p.cycle += length * time.Duration(item.Repeat*max(1, item.Weight))
	}
	if len(p.items) == 0 && s.spec.EndAction != "source" {
		return program{}, errors.New("no playable items in the virtual program")
	}
	if len(p.items) != 0 && (s.spec.Order == "shuffle" || s.spec.Order == "weighted") {
		p.order = &playlistOrder{seed: uint64(s.spec.Seed), round: -1}
		p = p.forRound(0)
	}
	return p, nil
}

// ValidateClipLength checks the temporal and spatial bounds against already-probed metadata.
// It never opens a file or starts a process, so editor preflight can reuse it.
func ValidateClipLength(item config.VirtualItem, info assets.Metadata, fps int) error {
	if fps == 0 {
		fps = 10
	}
	if info.Kind == "image" && item.DurationMS == 0 && item.StartMS == 0 {
		item.DurationMS = 1000 // permanent, single image validated by VirtualSource.Validate
	}
	_, err := itemLength(item, info, fps)
	return err
}

func itemLength(item config.VirtualItem, info assets.Metadata, fps int) (time.Duration, error) {
	if err := checkClipCrop(item, info); err != nil {
		return 0, err
	}
	length, err := clipSpan(item, info, fps)
	if err != nil {
		return 0, err
	}
	length = length * 100 / time.Duration(speedPct(item))
	// A nonempty item always has a complete last picture. Use a stable
	// integer grid so repeated clips have deterministic program offsets.
	pictures := (int64(length)*int64(fps) + int64(time.Second) - 1) / int64(time.Second)
	return time.Duration(pictures) * time.Second / time.Duration(fps), nil
}

func checkClipCrop(item config.VirtualItem, info assets.Metadata) error {
	if item.Crop == nil {
		return nil
	}
	width, height := info.Width, info.Height
	if info.Kind == "video" && info.VideoRotation%180 != 0 {
		width, height = height, width
	}
	if item.Source != "" || info.Kind != "image" && info.Kind != "video" || !item.Crop.Fits(width, height) {
		return ErrClipCrop
	}
	return nil
}

func speedPct(item config.VirtualItem) int {
	if item.SpeedPct == 0 {
		return 100
	}
	return item.SpeedPct
}

func clipSpan(item config.VirtualItem, info assets.Metadata, fps int) (time.Duration, error) {
	if fps < 1 || fps > 30 || item.StartMS < 0 || item.StartMS >= 600000 || item.DurationMS < 0 || item.DurationMS > 600000-item.StartMS {
		return 0, errors.New("invalid virtual clip timing")
	}
	const millisecond = time.Millisecond
	length := time.Duration(item.DurationMS) * millisecond
	if item.Source != "" {
		if length*time.Duration(fps) < time.Second || item.StartMS != 0 || speedPct(item) != 100 {
			return 0, errors.New("virtual live input requires normal speed and at least one full picture")
		}
	} else if info.Kind == "video" {
		span := time.Duration(math.Round(info.VideoDurationSeconds*float64(time.Second))) - time.Duration(item.StartMS)*millisecond
		if span <= 0 || length > span+millisecond {
			return 0, errors.New("virtual video clip exceeds the picture duration")
		}
		if length == 0 {
			length = span
		}
	} else if info.Kind != "image" || item.StartMS != 0 {
		return 0, errors.New("unsupported virtual clip")
	}
	if length <= 0 {
		return 0, errors.New("virtual program requires a positive item duration")
	}
	return length, nil
}

type programPosition struct {
	item          programItem
	offset        time.Duration
	remaining     time.Duration
	untilNextItem time.Duration
	ended         bool
}

func (p program) position(at time.Duration) programPosition {
	index := p.slotAt(at)
	item := p.slot(index)
	if at >= p.cycle {
		return programPosition{item: item, offset: item.length, ended: true}
	}
	slotOffset := at - p.slotStart(index)
	offset := slotOffset % item.length
	return programPosition{item: item, offset: offset, remaining: item.length - offset,
		untilNextItem: item.length*time.Duration(item.item.Repeat) - slotOffset}
}

func (p program) occurrence(at, phase time.Duration, epoch uint64) programOccurrence {
	if !p.limited || phase >= p.cycle {
		return programOccurrence{}
	}
	index := p.slotAt(phase)
	if item := p.slot(index); item.item.RateLimit != nil {
		return programOccurrence{slot: at - phase + p.slotStart(index), index: item.index + 1, epoch: epoch}
	}
	return programOccurrence{}
}

func (s *Source) programOffset(now time.Time) time.Duration {
	switch s.spec.Clock {
	case "resume":
		return time.Duration(s.progress.Load())
	case "advance", "wall":
		return max(0, now.Sub(s.programStart))
	default:
		return 0
	}
}

func (s *Source) runProgram(ctx context.Context, catalog *assets.Catalog, executable string, muxer *media.ProgramMuxer, request *playbackRequest) error {
	if request.backup != "" {
		return s.encodeAsset(ctx, catalog, executable, muxer, encodingPart{file: request.backup, frozen: true, revision: request.revision})
	}
	// Navigation addresses the immutable plan displayed to the operator.
	// Re-probing every item on a pause or jump would add unnecessary disk
	// copies and could map a pending jump to a different item. Staging
	// still validates the selected bytes on every encoder start.
	var p program
	if request.pending || request.held() {
		s.control.mu.Lock()
		p = s.control.plan
		s.control.mu.Unlock()
	}
	if len(p.items) == 0 {
		var err error
		p, err = s.program(ctx, catalog)
		if err != nil {
			return err
		}
		s.setProgram(p)
	}
	// The only local asset may have vanished between preflight and PLAY.
	// The configured ending camera does not depend on the asset directory.
	if len(p.items) == 0 {
		return s.playEndingSource(ctx, catalog, executable, muxer, 0, request.revision, false)
	}
	if s.programStart.IsZero() {
		s.programStart = time.Now()
	}
	continuing := false
	if insert := request.insert; insert != nil {
		entry := insert.item
		now := time.Now()
		if active, deadline := entry.window.Change(now); active && s.programAvailability(p, now, programOccurrence{}).has(entry) {
			part := encodingPart{
				itemIndex: entry.index + 1,
				asset:     entry.asset,
				file:      entry.item.File, item: entry.item, start: time.Duration(entry.item.StartMS) * time.Millisecond,
				length: entry.length, deadline: deadline, window: entry.window,
				revision: request.revision, insert: insert, transition: entry.transition(0),
			}
			err := s.encodeAsset(ctx, catalog, executable, muxer, part)
			if errors.Is(err, errProgramSuperseded) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == nil {
				continuing = true
			} else {
				s.output.Flush()
				if !errors.Is(err, errProgramWindowChanged) {
					s.skipped.Add(1)
				}
			}
		}
		s.finishInsertion(request)
	}
	at := s.programOffset(time.Now())
	if request.pending || request.held() {
		at = request.at
		// A live transport override applies to the current audience. The
		// scheduled wall origin must survive the next cold admission.
		if s.spec.Clock == "advance" && !request.held() {
			s.programStart = time.Now().Add(-at)
		}
	}
	fps := time.Duration(s.spec.FPS)
	loop := s.spec.EndAction == "loop"
	// For a deliberately stopped non-shared clock, rejoining after the end
	// leaves the channel stopped. The shared clock starts over after idle.
	var failed uint32
	var failCount int
	for ctx.Err() == nil {
		// Keep headroom even if time.Sub saturated for an ancient wall clock.
		if loop && at > time.Duration(math.MaxInt64)-p.cycle {
			at %= p.cycle
		}
		next, phase := p.atRound(at, loop)
		if next.order != p.order {
			p = next
			s.setProgram(p)
		}
		position := p.position(phase)
		occurrence := p.occurrence(at, phase, request.epoch)
		var deadline time.Time
		if p.restricted() && (!position.ended || s.spec.EndAction == "hold") {
			now := time.Now()
			eligible := s.programAvailability(p, now, occurrence)
			if !eligible.has(position.item) {
				s.finishOccurrence(occurrence)
				s.releaseExpiredPause(request)
			}
			if eligible.items == 0 {
				if eligible.next.IsZero() && eligible.changed == nil && s.spec.EndAction == "source" {
					return s.playEndingSource(ctx, catalog, executable, muxer, p.cycle, request.revision, continuing)
				}
				err := s.waitForAvailability(ctx, catalog, executable, muxer, *request, eligible, at)
				if !errors.Is(err, errProgramWindowChanged) {
					return err
				}
				// A valid emergency card is an active broadcast. Re-evaluate
				// on the same muxer and plan. Only advancing clocks consume
				// programme time while the card is on screen.
				if s.spec.Clock == "wall" || s.spec.Clock == "advance" {
					at = s.programOffset(time.Now())
				}
				failed, failCount, continuing = 0, 0, false
				request.airtime = newAirtime(eligible.next)
				s.state.Store(connecting)
				continue
			}
			eligible.items &^= failed
			if eligible.items == 0 {
				return errors.New("no available virtual program item could be encoded")
			}
			if !position.ended && !eligible.has(position.item) {
				if dst, ok := p.eligibleFrom(at, loop, eligible); ok {
					at = dst
				} else {
					at = p.cycle
				}
				continue
			}
			if position.ended && s.spec.EndAction == "hold" {
				position = p.eligibleLast(eligible)
			}
			_, deadline = position.item.window.Change(now)
		}
		if position.ended && s.spec.EndAction == "stop" {
			s.programPosition.Store(int64(p.cycle))
			if s.programLimited {
				if err := s.clearProgramPicture(ctx, catalog, executable, muxer, request.revision); err != nil {
					return err
				}
			}
			return errPlaybackEnded
		}
		if position.ended && s.spec.EndAction == "source" {
			return s.playEndingSource(ctx, catalog, executable, muxer, p.cycle, request.revision, continuing)
		}
		if !position.ended {
			if failed&(uint32(1)<<position.item.index) != 0 {
				at += position.untilNextItem
				continue
			}
			// Seek to the current output picture, not a fractional instant
			// beyond the last decodable frame. Allow for ns truncation.
			index := (position.offset*fps + fps - 1) / time.Second
			aligned := index * time.Second / fps
			at += aligned - position.offset
			position.untilNextItem += position.offset - aligned
			position.offset = aligned
			position.remaining = position.item.length - aligned
			if position.remaining <= 0 {
				continue
			}
		}
		item := position.item.item
		start := time.Duration(item.StartMS)*time.Millisecond + position.offset*time.Duration(speedPct(item))/100
		part := encodingPart{
			file:         item.File,
			asset:        position.item.asset,
			item:         item,
			itemIndex:    position.item.index + 1,
			start:        start,
			length:       position.remaining,
			continuation: continuing,
			programAt:    at,
			revision:     request.revision,
			deadline:     deadline,
			window:       position.item.window,
			transition:   position.item.transition(position.offset),
			occurrence:   occurrence,
		}
		if position.ended {
			part.frozen = true
			switch s.spec.EndAction {
			case "image":
				part.file, part.start = s.spec.EndFile, 0
				part.item = config.VirtualItem{}
				part.itemIndex = 0
				part.transition = transition{}
				part.deadline, part.window = time.Time{}, nil
			default:
				// Decode the exact last output sample, then release the child
				// and repeat a bounded GOP in Go, as for an operator pause.
				last := frameTime(frameCount(position.item.length, s.spec.FPS)-1, s.spec.FPS)
				part.start = time.Duration(item.StartMS)*time.Millisecond + last*time.Duration(speedPct(item))/100
				part.transition = position.item.transition(last)
			}
		} else if request.paused {
			part.length, part.frozen = 0, true
		} else if loop && s.spec.File != "" && s.spec.StartMS == 0 && s.spec.DurationMS == 0 && (phase == 0 || p.permanent) {
			// Once the initial partial clip completes, resume the efficient
			// single-decoder loop even after a manual transport override.
			part.start, part.length, part.nativeLoop = 0, 0, true
		} else if s.spec.EndAction == "hold" && at+part.length >= p.cycle {
			part.hold = true
		}
		s.programPosition.Store(int64(at))
		if request.airtime != nil && part.itemIndex != 0 && part.file != "" {
			part.airtime = request.airtime
			part.airtime.selected = time.Now()
		}
		request.airtime = nil
		err := s.encodeAsset(ctx, catalog, executable, muxer, part)
		if errors.Is(err, errProgramSuperseded) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errProgramWindowChanged) {
			// A pause or held final frame cannot extend a restricted item.
			// Re-evaluate from this slot, preserving the absolute round.
			if part.hold && time.Duration(s.programPosition.Load()) >= p.cycle {
				at = p.cycle
			}
			s.output.Flush()
			s.finishOccurrence(occurrence)
			s.releaseExpiredPause(request)
			continuing = false
			continue
		}
		if err == nil && part.length > 0 {
			failed, failCount = 0, 0
			continuing = true
			at += position.remaining
			if position.remaining >= position.untilNextItem {
				s.finishOccurrence(occurrence)
			}
			if s.spec.Clock == "resume" {
				s.progress.Store(int64(at))
			}
			continue
		}
		// A failed encoder must compete for another start on retry. Intentional
		// transport changes already returned above with the admitted slot intact.
		s.finishOccurrence(occurrence)
		if position.ended || part.frozen || len(p.items) == 1 && s.spec.EndAction != "source" {
			return err
		}
		// Skip all remaining occurrences of a changed or unreadable entry
		// until another entry plays. A high weight cannot cause a storm of
		// repeated probe or encoder starts for one broken asset.
		s.skipped.Add(1)
		failed |= uint32(1) << position.item.index
		failCount++
		if failCount >= len(p.items) {
			if s.spec.EndAction == "source" {
				return s.playEndingSource(ctx, catalog, executable, muxer, p.cycle, request.revision, false)
			}
			return errors.New("no virtual program item could be encoded")
		}
		at += position.untilNextItem
		continuing = false
	}
	return ctx.Err()
}

func (s *Source) playEndingSource(ctx context.Context, catalog *assets.Catalog, executable string, muxer *media.ProgramMuxer, position time.Duration, revision uint64, continuing bool) error {
	s.programPosition.Store(int64(position))
	return s.encodeAsset(ctx, catalog, executable, muxer, encodingPart{
		item:   config.VirtualItem{Source: s.spec.EndSource, Filter: s.spec.EndFilter},
		frozen: true, revision: revision, continuation: continuing,
	})
}

func seconds(d time.Duration) string { return fmt.Sprintf("%.6f", d.Seconds()) }
