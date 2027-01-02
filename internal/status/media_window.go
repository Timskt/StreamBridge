package status

import "time"

// MediaWindow compares consecutive observations from the gateway monitor.
// It retains only the latest interval. Queue depth is an observation at the
// end, while the discard and frame totals are deltas between observations.
type MediaWindow struct {
	Start     time.Time         `json:"start"`
	End       time.Time         `json:"end"`
	ElapsedMS float64           `json:"elapsed_ms"`
	Inputs    []MediaInputDelta `json:"inputs,omitempty"`
	Encoding  []EncodingDelta   `json:"encoding,omitempty"`
	Playbacks []PlaybackDelta   `json:"playbacks,omitempty"`
}

type QueueDelta struct {
	Queued         int     `json:"queued"`
	DiscardedVideo *uint64 `json:"discarded_video,omitempty"`
}

type MediaInputDelta struct {
	Source  string     `json:"source"`
	Frames  *uint64    `json:"frames,omitempty"`
	PSQueue QueueDelta `json:"ps_queue"`
	AUQueue QueueDelta `json:"au_queue"`
}

// EncodingSample is collected at the monitor's sampling boundary without
// querying CPU or memory for the encoder. It is never persisted or exported.
type EncodingSample struct {
	Source, Filter, Channel                                  string
	Generation, Starts                                       uint64
	State                                                    string
	InputFrames, OutputFrames, SkippedFrames, DiscardedVideo uint64
	Queued                                                   int
}

type EncodingDelta struct {
	Source        string     `json:"source"`
	Filter        string     `json:"filter,omitempty"`
	Channel       string     `json:"channel,omitempty"`
	State         string     `json:"state"`
	InputFrames   *uint64    `json:"input_frames,omitempty"`
	OutputFrames  *uint64    `json:"output_frames,omitempty"`
	SkippedFrames *uint64    `json:"skipped_frames,omitempty"`
	Queue         QueueDelta `json:"queue"`
}

type PlaybackDelta struct {
	ID            uint64     `json:"id"`
	TargetNumber  int        `json:"target_number,omitempty"` // One-based within this snapshot's source.
	Filter        string     `json:"filter,omitempty"`
	Channel       string     `json:"channel,omitempty"`
	WrittenFrames *uint64    `json:"written_frames,omitempty"`
	SlowWrites    *uint64    `json:"slow_writes,omitempty"`
	PreviousWrite bool       `json:"previous_write,omitempty"`
	Queue         QueueDelta `json:"queue"`
}

func delta(before, after uint64) *uint64 {
	if after < before {
		return nil
	}
	return new(after - before)
}

func (m *Monitor) measureMedia(previous Sample, now time.Time, current Snapshot) *MediaWindow {
	elapsed := now.Sub(previous.Time)
	if previous.Time.IsZero() || elapsed <= 0 || !current.Running || !previous.Running {
		return nil
	}
	w := &MediaWindow{Start: previous.Time, End: now, ElapsedMS: elapsed.Seconds() * 1000}
	// A target label and device ID can both be reused on another registrar.
	// Link only registrations present in the bounded INVITE ring. Their
	// positions may change on reload, even if the dialogs stay alive.
	targetNumbers := make(map[uint64]int)
	for i := range current.Playbacks {
		call := &current.Playbacks[i]
		if call.ClosedMS == nil && call.AnswerMS != nil && call.TargetGeneration != 0 {
			targetNumbers[call.TargetGeneration] = 0
		}
	}
	var inputs map[string]*Source
	for i := range current.Sources {
		s := &current.Sources[i]
		if len(targetNumbers) > 0 {
			for j := range s.Targets {
				generation := s.Targets[j].Generation
				if _, ok := targetNumbers[generation]; ok {
					targetNumbers[generation] = j + 1
				}
			}
		}
		// RTSP sources can reorder when a GB target is added or removed.
		var old *Source
		if i < len(previous.Sources) && previous.Sources[i].ID == s.ID {
			old = &previous.Sources[i]
		} else {
			if inputs == nil {
				inputs = indexSources(previous.Sources)
			}
			old = inputs[s.ID]
		}
		row := MediaInputDelta{Source: s.ID, PSQueue: QueueDelta{Queued: s.PSQueue.QueuedFrames}, AUQueue: QueueDelta{Queued: s.AUQueue.QueuedFrames}}
		if old != nil && old.Generation == s.Generation && !s.Connection.IsZero() && old.Connection.Equal(s.Connection) &&
			old.Retries == s.Retries && old.UsingBackup == s.UsingBackup && old.State == "streaming" && s.State == "streaming" {
			row.Frames = delta(old.VideoFrames, s.VideoFrames)
			row.PSQueue.DiscardedVideo = delta(old.PSQueue.DroppedVideo, s.PSQueue.DroppedVideo)
			row.AUQueue.DiscardedVideo = delta(old.AUQueue.DroppedVideo, s.AUQueue.DroppedVideo)
		}
		w.Inputs = append(w.Inputs, row)
	}
	// The gateway sorts encoder observations by logical branch. Generations
	// distinguish hot replacements under the same source and filter labels.
	var encoders map[uint64]EncodingSample
	for i, b := range current.EncodingSamples {
		var old EncodingSample
		if i < len(m.encoders) && m.encoders[i].Generation == b.Generation {
			old = m.encoders[i]
		} else {
			if encoders == nil {
				encoders = make(map[uint64]EncodingSample, len(m.encoders))
				for _, sample := range m.encoders {
					encoders[sample.Generation] = sample
				}
			}
			old = encoders[b.Generation]
		}
		row := EncodingDelta{Source: b.Source, Filter: b.Filter, Channel: b.Channel, State: b.State, Queue: QueueDelta{Queued: b.Queued}}
		if b.Generation != 0 && b.Generation == old.Generation && b.Starts != 0 && b.Starts == old.Starts && b.State == "encoding" && old.State == "encoding" {
			row.InputFrames = delta(old.InputFrames, b.InputFrames)
			row.OutputFrames = delta(old.OutputFrames, b.OutputFrames)
			row.SkippedFrames = delta(old.SkippedFrames, b.SkippedFrames)
			row.Queue.DiscardedVideo = delta(old.DiscardedVideo, b.DiscardedVideo)
		}
		w.Encoding = append(w.Encoding, row)
	}
	// Playback histories are descending by the unique local reference. Walk
	// both bounded slices once, even when the recent ring wraps between reads.
	oldIndex := 0
	for _, p := range current.Playbacks {
		if p.ClosedMS != nil || p.AnswerMS == nil {
			continue
		}
		row := PlaybackDelta{ID: p.ID, TargetNumber: targetNumbers[p.TargetGeneration], Filter: p.MediaRoute.Filter,
			Channel: p.MediaRoute.Channel, PreviousWrite: p.PreviousWrite, Queue: QueueDelta{Queued: p.Queue.QueuedFrames}}
		for oldIndex < len(m.playbacks) && m.playbacks[oldIndex].ID > p.ID {
			oldIndex++
		}
		if oldIndex < len(m.playbacks) {
			old := &m.playbacks[oldIndex]
			if old.ID == p.ID && old.TargetGeneration == p.TargetGeneration && old.ClosedMS == nil &&
				old.ACKMS != nil && p.ACKMS != nil && old.MediaEpoch == p.MediaEpoch && old.MediaRoute == p.MediaRoute {
				row.WrittenFrames = delta(old.RouteVideoFrames, p.RouteVideoFrames)
				row.SlowWrites = delta(old.RouteSlowWrites, p.RouteSlowWrites)
				row.Queue.DiscardedVideo = delta(old.Queue.DroppedVideo, p.Queue.DroppedVideo)
			}
		}
		w.Playbacks = append(w.Playbacks, row)
	}
	return w
}
