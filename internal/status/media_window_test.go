package status

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"streambridge/internal/media"
)

func TestMediaWindowMeasuresOneInterval(t *testing.T) {
	start := time.Now()
	m := NewMonitor(start, 5, nil)
	m.EnableMediaWindow()
	observe := func(now time.Time, n uint64) {
		t.Helper()
		m.Record(now, Snapshot{Running: true,
			Sources: []Source{{ID: "camera", Flow: Flow{Generation: 1, VideoFrames: 32 * n}, State: "streaming", Connection: start,
				PSQueue: media.QueueStats{QueuedFrames: 7, DroppedVideo: 8 * n}, AUQueue: media.QueueStats{QueuedFrames: 4, DroppedVideo: 3 * n}}},
			EncodingSamples: []EncodingSample{{Source: "camera", Filter: "mask", Channel: "", Generation: 4, Starts: 2, State: "encoding",
				InputFrames: 29 * n, OutputFrames: 25 * n, SkippedFrames: 4 * n, Queued: 4, DiscardedVideo: 3 * n}},
			Playbacks: []Playback{
				{ID: 2, Source: "camera", AnswerMS: new(int64), ACKMS: new(int64), RouteVideoFrames: 25 * n, MediaRoute: PlaybackRoute{Filter: "mask"}},
				{ID: 1, Source: "camera", AnswerMS: new(int64), ACKMS: new(int64), RouteVideoFrames: 37,
					MediaRoute: PlaybackRoute{Filter: "mask"}, Queue: media.QueueStats{QueuedFrames: 7, DroppedVideo: 8 * n}},
			},
		})
	}
	observe(start, 1)
	if m.Current().MediaWindow != nil {
		t.Fatal("one observation produced a rate window")
	}
	end := start.Add(1250 * time.Millisecond)
	observe(end, 2)
	current := m.Current()
	w := current.MediaWindow
	if w == nil || w.Start != start || w.End != end || w.ElapsedMS != 1250 {
		t.Fatalf("wrong sampling interval: %+v", w)
	}
	input, encoder := w.Inputs[0], w.Encoding[0]
	if *input.Frames != 32 || input.PSQueue.Queued != 7 || *input.PSQueue.DiscardedVideo != 8 || *input.AUQueue.DiscardedVideo != 3 ||
		*encoder.InputFrames != 29 || *encoder.OutputFrames != 25 || *encoder.SkippedFrames != 4 || *encoder.Queue.DiscardedVideo != 3 {
		t.Fatalf("wrong input or encoding counters: %+v %+v", input, encoder)
	}
	if fast, slow := w.Playbacks[0], w.Playbacks[1]; *fast.WrittenFrames != 25 || *fast.Queue.DiscardedVideo != 0 ||
		*slow.WrittenFrames != 0 || slow.Queue.Queued != 7 || *slow.Queue.DiscardedVideo != 8 {
		t.Fatalf("wrong playback counters: %+v %+v", fast, slow)
	}
	data, err := json.Marshal(current)
	if err != nil || !bytes.Contains(data, []byte(`"written_frames":0`)) {
		t.Fatalf("JSON lost measured zero: %v", err)
	}
	diagnostics, err := json.Marshal(m.Diagnostics())
	if err != nil || bytes.Contains(diagnostics, []byte("media_window")) || bytes.Contains(diagnostics, []byte("mask")) || bytes.Contains(diagnostics, []byte("camera")) {
		t.Fatalf("diagnostics exposed recent window or local names: %s, %v", diagnostics, err)
	}
	observe(end, 3)
	if m.Current().MediaWindow != nil {
		t.Fatal("zero elapsed time produced rates")
	}
}

func TestMediaWindowIdentifiesReorderedRegistrations(t *testing.T) {
	start := time.Now()
	m := NewMonitor(start, 5, nil)
	m.EnableMediaWindow()
	observe := func(second int, generations ...uint64) {
		source := Source{ID: "camera"}
		for _, generation := range generations {
			source.Targets = append(source.Targets, Target{Flow: Flow{Generation: generation}, ID: "main", DeviceID: "device"})
		}
		m.Record(start.Add(time.Duration(second)*time.Second), Snapshot{Running: true, Sources: []Source{source},
			Playbacks: []Playback{{ID: 1, Source: source.ID, Target: "main", TargetGeneration: 17, MediaRoute: PlaybackRoute{Channel: "door"},
				AnswerMS: new(int64), ACKMS: new(int64), RouteVideoFrames: uint64(5 * second)}}})
	}
	observe(0, 17, 21)
	observe(1, 21, 17)
	if row := m.Current().MediaWindow.Playbacks[0]; row.TargetNumber != 2 || row.Channel != "door" || row.WrittenFrames == nil || *row.WrittenFrames != 5 {
		t.Fatalf("call did not follow its active registration: %+v", row)
	}
	observe(2, 21, 30)
	if row := m.Current().MediaWindow.Playbacks[0]; row.TargetNumber != 0 {
		t.Fatalf("retired target matched another registration: %+v", row)
	}
}

func TestMediaWindowRejectsIncomparableCounters(t *testing.T) {
	start := time.Now()
	input := Source{ID: "cam", Flow: Flow{Generation: 22, VideoFrames: 50}, Connection: start, State: "streaming"}
	encoder := EncodingSample{Source: "cam", Generation: 23, Starts: 1, InputFrames: 30, OutputFrames: 25, State: "encoding"}
	call := Playback{ID: 24, Source: "cam", AnswerMS: new(int64), ACKMS: new(int64), RouteVideoFrames: 25}
	for _, tt := range []struct {
		name                                          string
		change                                        func(*Snapshot)
		inputMissing, encoderMissing, playbackMissing bool
	}{
		{"new source", func(s *Snapshot) { s.Sources[0].Generation++ }, true, false, false},
		{"reconnected", func(s *Snapshot) { s.Sources[0].Connection = start.Add(time.Second) }, true, false, false},
		{"standby", func(s *Snapshot) { s.Sources[0].State = "standby" }, true, false, false},
		{"switched camera", func(s *Snapshot) { s.Sources[0].UsingBackup = true }, true, false, false},
		{"independent viewer", func(s *Snapshot) { s.Sources[0].Connection = time.Time{} }, true, false, false},
		{"new branch", func(s *Snapshot) { s.EncodingSamples[0].Generation++ }, false, true, false},
		{"restarted encoder", func(s *Snapshot) { s.EncodingSamples[0].Starts++ }, false, true, false},
		{"waiting for encoder", func(s *Snapshot) { s.EncodingSamples[0].State = "waiting_keyframe" }, false, true, false},
		{"rebound playback", func(s *Snapshot) { s.Playbacks[0].MediaEpoch++; s.Playbacks[0].PreviousWrite = true }, false, false, true},
		{"renamed branch", func(s *Snapshot) { s.Playbacks[0].MediaRoute.Filter = "alias" }, false, false, true},
		{"waiting for ACK", func(s *Snapshot) { s.Playbacks[0].ACKMS = nil }, false, false, true},
		{"reset counters", func(s *Snapshot) {
			s.Sources[0].VideoFrames = 0
			s.EncodingSamples[0].OutputFrames = 0
			s.Playbacks[0].RouteVideoFrames = 0
		}, true, true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := NewMonitor(start, 5, nil)
			m.EnableMediaWindow()
			fresh := func() Snapshot {
				return Snapshot{Running: true, Sources: []Source{input}, EncodingSamples: []EncodingSample{encoder}, Playbacks: []Playback{call}}
			}
			m.Record(start, fresh())
			second := fresh()
			tt.change(&second)
			m.Record(start.Add(time.Second), second)
			w := m.Current().MediaWindow
			if (w.Inputs[0].Frames == nil) != tt.inputMissing || (w.Encoding[0].OutputFrames == nil) != tt.encoderMissing ||
				(w.Playbacks[0].WrittenFrames == nil) != tt.playbackMissing || w.Playbacks[0].PreviousWrite != second.Playbacks[0].PreviousWrite {
				t.Fatalf("mismatched windows: input %+v, encoder %+v, playback %+v", w.Inputs[0], w.Encoding[0], w.Playbacks[0])
			}
		})
	}
}

func TestMediaWindowReorderAndPlaybackRing(t *testing.T) {
	start := time.Now()
	m := NewMonitor(start, 5, nil)
	m.EnableMediaWindow()
	sample := func(last uint64) Snapshot {
		calls := make([]Playback, 64)
		for i := range calls {
			calls[i] = Playback{ID: last - uint64(i), AnswerMS: new(int64), ACKMS: new(int64), RouteVideoFrames: last}
		}
		return Snapshot{Running: true,
			Sources: []Source{{ID: "a", Connection: start, State: "streaming", Flow: Flow{Generation: 1, VideoFrames: last}},
				{ID: "b", Connection: start, State: "streaming", Flow: Flow{Generation: 2, VideoFrames: 2 * last}}},
			EncodingSamples: []EncodingSample{{Filter: "a", Generation: 3, State: "encoding", Starts: 1, OutputFrames: 3 * last},
				{Filter: "b", Generation: 4, State: "encoding", Starts: 1, OutputFrames: 4 * last}}, Playbacks: calls}
	}
	m.Record(start, sample(64))
	next := sample(66)
	slices.Reverse(next.Sources)
	slices.Reverse(next.EncodingSamples)
	next.Playbacks[2].ClosedMS = new(int64)
	next.Playbacks[3].AnswerMS = nil
	m.Record(start.Add(time.Second), next)
	w := m.Current().MediaWindow
	if w.Inputs[0].Source != "b" || *w.Inputs[0].Frames != 4 || *w.Inputs[1].Frames != 2 ||
		w.Encoding[0].Filter != "b" || *w.Encoding[0].OutputFrames != 8 || *w.Encoding[1].OutputFrames != 6 {
		t.Fatalf("rates followed position instead of identity: %+v", w)
	}
	if len(w.Playbacks) != 62 || w.Playbacks[0].WrittenFrames != nil || w.Playbacks[1].WrittenFrames != nil ||
		w.Playbacks[2].ID != 62 || *w.Playbacks[2].WrittenFrames != 2 || w.Playbacks[61].ID != 3 || *w.Playbacks[61].WrittenFrames != 2 {
		t.Fatalf("window lost playback identity across the ring: %+v", w.Playbacks)
	}
	m.Record(start.Add(2*time.Second), Snapshot{})
	if got := m.Current(); got.MediaWindow != nil || got.Playbacks != nil {
		t.Fatalf("shutdown retained stale playback window: %+v", got)
	}
}
