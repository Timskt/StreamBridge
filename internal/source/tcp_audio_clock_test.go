package source

import (
	"bytes"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

type tcpAudioFixture struct {
	*recoveryCamera
	source      *RTSPSource
	ps, encoded media.Subscriber
}

func newTCPAudioFixture(t *testing.T) *tcpAudioFixture {
	t.Helper()
	camera, source, ps := startRecoveryCamera(t, 0)
	units, ok := source.Fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("subscribe to encoded units")
	}
	t.Cleanup(units.Stop)
	camera.video(t, 10, 0, camera.units[2][0])
	assertFirstKeyframePS(t, ps)
	readPSFrame(t, units)
	return &tcpAudioFixture{recoveryCamera: camera, source: source, ps: ps, encoded: units}
}

func (c *tcpAudioFixture) send(t *testing.T, seq uint16, ts uint32, value byte, size int) {
	t.Helper()
	pkt := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 8, SequenceNumber: seq, Timestamp: ts},
		Payload: bytes.Repeat([]byte{value}, size),
	}
	if err := c.stream.WritePacketRTP(c.audio, pkt); err != nil {
		t.Fatal(err)
	}
}

func (c *tcpAudioFixture) receive(t *testing.T, value byte, size int) int64 {
	t.Helper()
	data := bytes.Repeat([]byte{value}, size)
	au := readPSFrame(t, c.encoded).Unit
	if au == nil || !au.IsAudio() || !bytes.Equal(au.Payload, data) || au.PTS90k != au.DTS90k {
		t.Fatalf("expected audio AU %d", value)
	}
	if au.PTS90k < 0 {
		t.Fatalf("audio AU %d regressed to PTS %d", value, au.PTS90k)
	}
	ps := readPSFrame(t, c.ps)
	if ps.Marker || ps.Timestamp90k != uint32(au.PTS90k) || ps.DecodeTime90k != ps.Timestamp90k || !bytes.HasSuffix(ps.Payload, data) {
		t.Fatalf("audio %d at PTS %d absent from matching PS packet", value, au.PTS90k)
	}
	return au.PTS90k
}

func (c *tcpAudioFixture) checkVideo(t *testing.T, lost uint64) {
	t.Helper()
	picture := c.units[1][0]
	c.video(t, 11, 1, picture)
	for _, sub := range []media.Subscriber{c.ps, c.encoded} {
		frame := readPSFrame(t, sub)
		if !frame.Marker || frame.Random || frame.Discontinuity || frame.Timestamp90k != 3000 {
			t.Fatalf("audio interrupted video or emitted extra frames: marker=%t timestamp=%d", frame.Marker, frame.Timestamp90k)
		}
	}
	if status := c.source.Snapshot(); status.LostPackets != lost || status.Retries != 0 {
		t.Fatalf("lost %d, retries %d", status.LostPackets, status.Retries)
	}
}

func TestRTSPTCPClockRestartAudio(t *testing.T) {
	for _, tc := range []struct {
		name  string
		seq   uint16
		start uint32
	}{
		{"thirty_seconds", 300, 240_000},
		{"hours_at_sequence_wrap", 65533, 80_000_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			camera := newTCPAudioFixture(t)
			for i, ts := range []uint32{tc.start, tc.start + 160, tc.start + 320, 0, 160, 320, 480} {
				camera.send(t, tc.seq+uint16(i), ts, byte(i+1), 160)
			}
			var previous int64
			for i := range 7 {
				pts := camera.receive(t, byte(i+1), 160)
				if step := pts - previous; i > 0 && (step < 1800 || step > 9000 || i != 3 && step != 1800) {
					t.Fatalf("audio %d PTS %d -> %d (step %d)", i, previous, pts, step)
				}
				previous = pts
			}
			camera.checkVideo(t, 0)
		})
	}
}

func TestRTSPTCPAudioLateAndDuplicateAcrossWrap(t *testing.T) {
	camera := newTCPAudioFixture(t)
	camera.send(t, 65533, 0xffffff00, 1, 160)
	first := camera.receive(t, 1, 160)
	camera.send(t, 65534, 0xffffffa0, 2, 160)
	camera.send(t, 0, 224, 4, 160) // 65535 missing when its successor arrives
	camera.send(t, 65535, 64, 3, 160)
	camera.send(t, 65534, 0xffffffa0, 2, 160)
	camera.send(t, 0, 224, 4, 160)
	camera.send(t, 1, 384, 5, 160)
	for _, value := range []byte{2, 4, 5} {
		if step := camera.receive(t, value, 160) - first; step != int64(value-1)*1800 {
			t.Fatalf("audio %d moved PTS by %d ticks", value, step)
		}
	}
	camera.checkVideo(t, 1)
}

func TestRTSPTCPAudioIsolatedBadTimestamp(t *testing.T) {
	camera := newTCPAudioFixture(t)
	camera.send(t, 10, 80_000_000, 1, 160)
	first := camera.receive(t, 1, 160)
	camera.send(t, 11, 0, 2, 160) // a single bad clock, followed by the old timeline
	camera.send(t, 12, 80_000_320, 3, 160)
	camera.send(t, 13, 80_000_480, 4, 160)
	for _, value := range []byte{3, 4} {
		if step := camera.receive(t, value, 160) - first; step != int64(value-1)*1800 {
			t.Fatalf("audio %d moved PTS by %d ticks", value, step)
		}
	}
	camera.checkVideo(t, 0)
}

func TestRTSPTCPAudioRestartWithSilence(t *testing.T) {
	camera := newTCPAudioFixture(t)
	camera.send(t, 65534, 800_000, 1, 240)
	first := camera.receive(t, 1, 240)
	// Adjacent sequence numbers can have a gap in sample time when the
	// camera suppresses silence. A duplicate must not confirm a reset.
	camera.send(t, 65535, 0, 2, 160)
	camera.send(t, 65535, 0, 2, 160)
	camera.send(t, 65534, 800_000, 1, 240)
	camera.send(t, 0, 320, 3, 80)
	camera.send(t, 1, 480, 4, 160)
	second := camera.receive(t, 2, 160)
	if step := second - first; step < 2700 || step > 9000 {
		t.Fatalf("restart after 240 samples advanced %d ticks", step)
	}
	if camera.receive(t, 3, 80)-second != 3600 || camera.receive(t, 4, 160)-second != 5400 {
		t.Fatal("suppressed silence missing on restarted timeline")
	}
	camera.checkVideo(t, 0)
}

func TestRTSPTCPAudioProbeEndsAtVideoRecovery(t *testing.T) {
	camera := newTCPAudioFixture(t)
	camera.send(t, 100, 80_000_000, 1, 160)
	first := camera.receive(t, 1, 160)
	camera.send(t, 101, 0, 2, 160)
	// A lost picture followed by an IDR invalidates the pending audio.
	camera.video(t, 12, 2, camera.units[2][0])
	assertFirstKeyframePS(t, camera.ps)
	if frame := readPSFrame(t, camera.encoded); !frame.Random || !frame.Discontinuity {
		t.Fatal("pending audio escaped before video recovery")
	}
	camera.send(t, 102, 160, 3, 160)
	camera.send(t, 103, 320, 4, 160)
	recovered := camera.receive(t, 3, 160)
	if recovered <= first || camera.receive(t, 4, 160)-recovered != 1800 {
		t.Fatal("audio failed to recover after video loss")
	}
}

func TestTCPAudioProbe(t *testing.T) {
	now := time.Now()
	f := &format.G711{SampleRate: 8000, ChannelCount: 2, MULaw: true}
	start := &rtp.Packet{
		Header:  rtp.Header{SSRC: 7, SequenceNumber: 65535, Timestamp: 0xffffff80},
		Payload: make([]byte, 320),
	}
	probe := tcpAudioProbe{packet: start, at: now}
	for _, tc := range []struct {
		name  string
		ssrc  uint32
		seq   uint16
		step  uint32
		delay time.Duration
		want  bool
	}{
		{"stereo_wrap", 7, 0, 160, 20 * time.Millisecond, true},
		{"one_sample_short", 7, 0, 159, 0, false},
		{"previous_clock", 7, 0, 0xffffffff, 0, false},
		{"duplicate", 7, 65535, 160, 0, false},
		{"missing", 7, 1, 320, 0, false},
		{"new_sender", 8, 0, 160, 0, false},
		{"expired", 7, 0, 160, time.Second + 1, false},
		{"jump", 7, 0, 8001, 0, false},
	} {
		next := &rtp.Packet{Header: rtp.Header{SSRC: tc.ssrc, SequenceNumber: tc.seq, Timestamp: start.Timestamp + tc.step}}
		if got := probe.confirms(next, now.Add(tc.delay), f, time.Second); got != tc.want {
			t.Errorf("%s: confirmed=%t, want %t", tc.name, got, tc.want)
		}
	}
}

func BenchmarkTCPAudioClockGuard(b *testing.B) {
	b.Run("ordered", func(b *testing.B) {
		var loss interleavedLoss
		var lost atomic.Uint64
		clock := rtspTrackClock{ssrc: 7, audioSamples: 160}
		pkt := &rtp.Packet{Header: rtp.Header{SSRC: 7}}
		b.ReportAllocs()
		for b.Loop() {
			pkt.SequenceNumber++
			pkt.Timestamp += 160
			if !loss.observe(&lost, pkt) || clock.audioRewound(pkt) {
				b.Fatal("ordered packet rejected")
			}
			loss.finish(&lost)
			clock.previous = pkt.Timestamp
		}
	})
	b.Run("confirm", func(b *testing.B) {
		f := &format.G711{SampleRate: 8000, ChannelCount: 1}
		probe := tcpAudioProbe{packet: &rtp.Packet{Payload: make([]byte, 160)}, at: time.Now()}
		pkt := &rtp.Packet{Header: rtp.Header{SequenceNumber: 1, Timestamp: 160}}
		at := probe.at.Add(20 * time.Millisecond)
		b.ReportAllocs()
		for b.Loop() {
			if !probe.confirms(pkt, at, f, time.Second) {
				b.Fatal("clock reset rejected")
			}
		}
	})
}
