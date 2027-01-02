package gb28181

import (
	"strconv"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

func benchmarkCall(history *playbackHistory, target *targetState, tcp bool) *playbackCall {
	call := history.begin(target, time.Now())
	call.sdp(tcp)
	call.answer(media.QueueMonitor{}, status.PlaybackRoute{}, "configured", true)
	call.ack(time.Now())
	call.ready(true)
	key := media.PSFrame{Marker: true, Random: true}
	call.beforeWrite(key, false, 0)
	call.sent(key, time.Now())
	return call
}

// Isolate diagnostics from socket I/O and RTP packetization. A round models
// 25 video frames and 50 G.711 packets on the same call.
func BenchmarkPlaybackTelemetry(b *testing.B) {
	for _, transport := range []string{"udp", "tcp"} {
		b.Run(transport, func(b *testing.B) {
			call := benchmarkCall(new(playbackHistory), nil, transport == "tcp")
			frame := media.PSFrame{Payload: make([]byte, 1024)}
			b.ReportAllocs()
			for b.Loop() {
				for i := range 75 {
					frame.Marker = i%3 == 0
					call.beforeWrite(frame, false, 0)
					call.sent(frame, time.Now())
				}
			}
		})
	}
	b.Run("call", func(b *testing.B) {
		var history playbackHistory
		b.ReportAllocs()
		for b.Loop() {
			call := benchmarkCall(&history, nil, true)
			call.sent(media.PSFrame{Marker: true}, time.Now())
			call.end(0, "bye")
		}
	})
}

func BenchmarkPlaybackSnapshot(b *testing.B) {
	for _, mode := range []string{"empty", "active", "closed"} {
		b.Run(mode, func(b *testing.B) {
			m := &Manager{dialogs: newDialogRegistry()}
			for i := range 64 {
				id := strconv.Itoa(i)
				m.AddTarget("camera", config.Platform{ID: id}, nil)
				if mode == "empty" {
					continue
				}
				target := m.targets[i]
				call := benchmarkCall(&m.playbacks, target, true)
				if mode == "closed" {
					call.end(0, "bye")
					continue
				}
				entry := &dialogEntry{acked: make(chan struct{}), confirmed: time.Now(), session: &outputSession{playback: call}}
				close(entry.acked)
				m.dialogs.entries[dialogID{inviteID: inviteID{target: target}}] = entry
			}
			b.ReportAllocs()
			for b.Loop() {
				m.Snapshot()
			}
		})
	}
}
