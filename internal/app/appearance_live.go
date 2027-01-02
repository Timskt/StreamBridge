//go:build !lite && !liteweb

package app

import (
	"slices"
	"time"

	"streambridge/internal/media"
)

// Each rule holds an offset into its shared or output-specific timeline.
// Changing one rule never rewinds a sibling using the same encoder.
type appearanceLiveClock struct {
	clock      *media.DeliveryClock
	anchor     time.Duration
	runs       int
	skipped    int
	frozen     time.Duration
	awaitFrame bool
	afterFrame uint64
}

func (v *variant) configureLiveClock() {
	if v.director == nil || v.output == nil {
		return
	}
	all := false
	var targets []media.DeliveryTarget
	for _, s := range v.appearances {
		if !s.needsDeliveryClock() {
			if s.live != nil {
				s.live.clock = nil
			}
			continue
		}
		if s.plan.LiveDuration == nil || s.plan.LiveDuration.Output == nil {
			all = true
			continue
		}
		target := media.DeliveryTarget(*s.plan.LiveDuration.Output)
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	v.director.liveClock = v.output.TrackDeliveries(all, targets...)
	for _, s := range v.appearances {
		if s.plan.LiveDuration == nil || !s.needsDeliveryClock() {
			continue
		}
		clock := v.director.liveClock
		if output := s.plan.LiveDuration.Output; output != nil {
			clock = v.output.DeliveryClock(media.DeliveryTarget(*output))
		}
		if s.live == nil {
			s.live = &appearanceLiveClock{}
		}
		if s.live.clock != clock {
			// Only charge deliveries since attaching to this clock. Time
			// accrued by other rules while this rule was paused is excluded.
			p := clock.Progress(false)
			s.live.clock = clock
			s.live.anchor = p.Total - s.live.frozen
			s.live.afterFrame = p.Frames
		}
	}
}

func (s *appearanceState) needsDeliveryClock() bool {
	return s.waitingForStart() || !s.paused && s.plan.LiveDuration != nil &&
		(s.live == nil || s.active || s.plan.LiveDuration.ThresholdSeconds(s.liveSlots()) > 0)
}

func (s *appearanceState) waitingForStart() bool {
	return s.plan.Rule.Mode == "live_start" && s.epoch == 0 && !s.suppressed && !s.paused && !s.firstSkipped
}

func (s *appearanceState) elapsedLive(p media.DeliveryProgress) time.Duration {
	if s.paused || s.live.clock == nil {
		return s.live.frozen
	}
	if s.active && s.plan.LiveDuration.Repeat == "after_finish" {
		return 0
	}
	elapsed := p.Total - s.live.anchor
	if s.plan.LiveDuration.Continuity == "continuous" {
		elapsed = min(elapsed, p.Continuous)
	}
	return max(0, elapsed)
}

func (s *appearanceState) advanceLive(now time.Time, nextEpoch func() uint64) {
	threshold := s.plan.LiveDuration.ThresholdSeconds(s.liveSlots())
	if s.active || threshold == 0 {
		return
	}
	p := s.live.clock.Progress(false)
	if s.live.awaitFrame {
		if !p.Live || p.Frames <= s.live.afterFrame {
			return
		}
		s.live.awaitFrame = false
	}
	if !p.Live || s.elapsedLive(p) < time.Duration(threshold)*time.Second {
		return
	}
	s.suppressed = false
	if s.skipLive(p) {
		return
	}
	if s.trigger(now, "live_duration", nextEpoch) {
		s.live.anchor = p.Total
		s.live.runs++
	}
}

type deliverySamples map[*media.DeliveryClock]media.DeliveryProgress

func (samples deliverySamples) get(clock *media.DeliveryClock, targets bool) media.DeliveryProgress {
	if clock == nil {
		return media.DeliveryProgress{}
	}
	if sample, ok := samples[clock]; ok {
		return sample
	}
	sample := clock.Progress(targets)
	samples[clock] = sample
	return sample
}

type liveThreshold struct {
	next  time.Duration
	after uint64
}

type liveThresholds map[*media.DeliveryClock]liveThreshold

// Each timeline needs only its earliest threshold. All timelines wake the
// same rendition watcher. Active rules already get an EOF or expiry wakeup.
func (v *variant) liveThresholds() liveThresholds {
	if v.director == nil {
		return nil
	}
	samples := make(deliverySamples)
	var thresholds liveThresholds
	for _, s := range v.appearances {
		clock := v.director.liveClock
		candidate := liveThreshold{next: media.OnFirstDelivery}
		if !s.waitingForStart() {
			if s.live == nil || s.live.clock == nil || s.active || s.paused {
				continue
			}
			seconds := s.plan.LiveDuration.ThresholdSeconds(s.liveSlots())
			if seconds == 0 {
				continue
			}
			clock = s.live.clock
			p := samples.get(clock, false)
			at := p.Total - s.elapsedLive(p) + time.Duration(seconds)*time.Second
			if s.live.awaitFrame && p.Frames <= s.live.afterFrame {
				candidate.after = s.live.afterFrame
			} else if at > p.Total {
				candidate.next = at
			}
		}
		if clock == nil {
			continue
		}
		if thresholds == nil {
			thresholds = make(liveThresholds)
		}
		current, ok := thresholds[clock]
		if !ok || candidate.next < current.next || candidate.next == current.next && candidate.after < current.after {
			thresholds[clock] = candidate
		}
	}
	return thresholds
}

func (t liveThresholds) arm(wake chan<- struct{}) {
	for clock, threshold := range t {
		clock.ArmFrom(threshold.next, threshold.after, wake)
	}
}

func (s *appearanceState) liveStatus(p media.DeliveryProgress) *AppearanceLiveDurationStatus {
	threshold := s.plan.LiveDuration.ThresholdSeconds(s.liveSlots())
	status := &AppearanceLiveDurationStatus{ThresholdSeconds: threshold, Runs: s.live.runs}
	if output := s.plan.LiveDuration.Output; output != nil {
		status.Output = new(*output)
	}
	if s.checkpoint != nil && s.plan.LiveDuration.Restart == "resume" {
		status.Checkpoint = s.checkpoint.storage.status()
	}
	if s.paused {
		status.ElapsedSeconds, status.PauseReason = int(s.live.frozen/time.Second), "rule_paused"
		return status
	}
	if s.live.clock == nil {
		status.PauseReason = "max_runs"
		return status
	}
	status.ElapsedSeconds, status.Targets = int(s.elapsedLive(p)/time.Second), p.Targets
	if threshold > 0 && !(s.active && s.plan.LiveDuration.Repeat == "after_finish") {
		status.RemainingSeconds = new(max(0, threshold-status.ElapsedSeconds))
	}
	switch {
	case s.active:
		status.PauseReason = "active_playback"
	case threshold == 0:
		status.PauseReason = "max_runs"
	case s.live.awaitFrame && p.Frames <= s.live.afterFrame:
		status.PauseReason = "awaiting_live_frame"
	case p.Stalled:
		status.PauseReason = "output_stalled"
	case !p.Live:
		status.PauseReason = "no_live_output"
	}
	return status
}
