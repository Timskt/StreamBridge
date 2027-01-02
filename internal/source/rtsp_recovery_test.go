package source

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

// These tests drive the camera packet by packet. Interleaved TCP preserves
// the order of both tracks and lets gortsplib report a gap immediately.
type recoveryCamera struct {
	*rtspFixture
	playing chan struct{}
}

func (c *recoveryCamera) OnPlay(*gortsplib.ServerHandlerOnPlayCtx) (*base.Response, error) {
	return &base.Response{StatusCode: base.StatusOK}, nil
}

func (c *recoveryCamera) OnResponse(_ *gortsplib.ServerConn, res *base.Response) {
	// The stream adds the reader after OnPlay returns, before sending RTP-Info.
	if res.Header["RTP-Info"] != nil {
		select {
		case c.playing <- struct{}{}:
		default:
		}
	}
}

func startRecoveryCamera(t *testing.T, timeout time.Duration) (*recoveryCamera, *RTSPSource, media.Subscriber) {
	t.Helper()
	camera := &recoveryCamera{playing: make(chan struct{}, 1)}
	url, _ := startRTSPFixture(t, func(_ *testing.T, server *gortsplib.Server) {
		camera.rtspFixture = server.Handler.(*rtspFixture)
		server.Handler = camera
	})
	source := &RTSPSource{
		URL: url, Transport: "tcp", Fanout: media.NewFanout(32),
		ReadTimeout: timeout, MinDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	sub := source.Fanout.Subscribe(ctx)
	done := make(chan error, 1)
	go func() { done <- source.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		sub.Stop()
		if err := <-done; err != context.Canceled {
			t.Errorf("source exited with %v", err)
		}
	})
	select {
	case <-camera.playing:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for PLAY")
	}
	return camera, source, sub
}

func (c *recoveryCamera) video(t *testing.T, seq uint16, frame uint32, nalu []byte) {
	t.Helper()
	c.videoAtTimestamp(t, seq, 90000+frame*3000, nalu)
}

func (c *recoveryCamera) videoAtTimestamp(t *testing.T, seq uint16, timestamp uint32, nalu []byte) {
	t.Helper()
	pkt := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: seq, Timestamp: timestamp, Marker: true},
		Payload: nalu,
	}
	if err := c.stream.WritePacketRTP(c.media, pkt); err != nil {
		t.Fatal(err)
	}
}

func TestRTSPExtendedPTSAndRTPTimestampWrap(t *testing.T) {
	camera, source, sub := startRecoveryCamera(t, 0)
	idr, predictive := camera.units[2][0], camera.units[1][0]
	camera.videoAtTimestamp(t, 10, 90000, idr)
	assertFirstKeyframePS(t, sub)

	// Each increment stays below half the RTP clock range so the decoder can
	// extend the timestamp unambiguously, while crossing the 32-bit boundary.
	for seq, wantPTS := range []int64{1_500_000_000, 3_000_000_000, 4_250_000_000, 4_300_000_000} {
		camera.videoAtTimestamp(t, uint16(11+seq), uint32(wantPTS+90000), predictive)
		frame := readPSFrame(t, sub)
		if frame.Timestamp90k != uint32(wantPTS) {
			t.Fatalf("RTP timestamp = %d, want low 32 bits of extended PTS %d", frame.Timestamp90k, wantPTS)
		}
	}

	deadline := time.Now().Add(time.Second)
	for source.Snapshot().PTS90k != 4_300_000_000 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := source.Snapshot().PTS90k; got != 4_300_000_000 {
		t.Fatalf("source PTS = %d, want extended value 4300000000 after RTP timestamp wrap", got)
	}
}

func (c *recoveryCamera) audioPacket(t *testing.T, seq uint16) {
	t.Helper()
	pkt := &rtp.Packet{
		Header:  rtp.Header{Version: 2, PayloadType: 8, SequenceNumber: seq, Timestamp: 8000 + uint32(seq)*160},
		Payload: bytes.Repeat([]byte{0xd5}, 160),
	}
	if err := c.stream.WritePacketRTP(c.audio, pkt); err != nil {
		t.Fatal(err)
	}
}

func TestRTSPAudioLossKeepsPredictiveVideo(t *testing.T) {
	camera, source, sub := startRecoveryCamera(t, 0)
	idr, predictive := camera.units[2][0], camera.units[1][0]
	camera.video(t, 10, 0, idr)
	assertFirstKeyframePS(t, sub)
	camera.audioPacket(t, 0)
	camera.audioPacket(t, 2)
	camera.video(t, 11, 1, predictive)
	for range 2 {
		if audio := readPSFrame(t, sub); audio.Marker || !bytes.Contains(audio.Payload, bytes.Repeat([]byte{0xd5}, 160)) {
			t.Fatal("missing G.711 A-law packet around the audio gap")
		}
	}
	if got := source.Snapshot().LostPackets; got != 1 {
		t.Fatalf("source reported %d lost packets, want one audio packet", got)
	}
	frame := readPSFrame(t, sub)
	if !frame.Marker || frame.Random || frame.Discontinuity || !bytes.Contains(frame.Payload, predictive) {
		t.Fatal("audio loss interrupted the next predictive video frame")
	}
}

func TestRTSPG711PayloadLifetime(t *testing.T) {
	for _, transport := range []string{"tcp", "udp"} {
		t.Run(transport, func(t *testing.T) {
			camera, source, ps := startKeyframeCamera(t, transport, "off", "")
			au, ok := source.Fanout.SubscribeUnits(t.Context())
			if !ok {
				t.Fatal("subscribe to encoded units")
			}
			defer au.Stop()
			camera.video(t, 10, 0, camera.units[2][0])
			assertFirstKeyframePS(t, ps)
			if frame := readPSFrame(t, au); !frame.Random || frame.Unit == nil {
				t.Fatal("missing initial encoded picture")
			}
			// Read PS immediately. Keep the AU queue full until the source
			// has processed all eight distinct RTP payloads.
			for i := range 8 {
				pkt := &rtp.Packet{
					Header:  rtp.Header{Version: 2, PayloadType: 8, SequenceNumber: uint16(i), Timestamp: 8000 + uint32(i)*160},
					Payload: bytes.Repeat([]byte{byte(0xa0 + i)}, 160),
				}
				switch i {
				case 1:
					pkt.Padding, pkt.Header.PaddingSize = true, 80
				case 3:
					if err := pkt.SetExtension(1, bytes.Repeat([]byte{0x42}, 64)); err != nil {
						t.Fatal(err)
					}
				}
				if err := camera.stream.WritePacketRTP(camera.audio, pkt); err != nil {
					t.Fatal(err)
				}
				if got := readPSFrame(t, ps); got.Marker || !bytes.HasSuffix(got.Payload, pkt.Payload) {
					t.Fatalf("incorrect G.711 PS payload at packet %d", i)
				}
			}
			for i := range 8 {
				frame := readPSFrame(t, au)
				if frame.Unit == nil || frame.Codec != media.CodecG711A || !bytes.Equal(frame.Unit.Payload, bytes.Repeat([]byte{byte(0xa0 + i)}, 160)) {
					t.Fatalf("delayed reader lost or overwrote packet %d", i)
				}
				if cap(frame.Unit.Payload) != len(frame.Unit.Payload) {
					t.Fatalf("packet %d retained oversized receive buffer: cap=%d", i, cap(frame.Unit.Payload))
				}
			}
		})
	}
}

func TestRTSPVideoLossWaitsForIDRAfterSequenceWrap(t *testing.T) {
	camera, source, sub := startRecoveryCamera(t, 0)
	idr, predictive := camera.units[2][0], camera.units[1][0]
	camera.video(t, 65535, 0, idr)
	assertFirstKeyframePS(t, sub)
	camera.video(t, 0, 1, predictive)
	frame := readPSFrame(t, sub)
	if frame.Random || frame.Discontinuity || !bytes.Contains(frame.Payload, predictive) || source.Snapshot().LostPackets != 0 {
		t.Fatal("video sequence wrap was treated as a packet loss")
	}
	camera.video(t, 2, 3, predictive) // packet 1 was lost
	camera.video(t, 3, 4, predictive)
	camera.video(t, 4, 5, idr) // only the IDR NALU is in this packet
	recovered := assertFirstKeyframePS(t, sub)
	if recovered.Timestamp90k <= frame.Timestamp90k || source.Snapshot().LostPackets != 1 {
		t.Fatal("expected exactly one lost video packet and advancing timestamps")
	}
	for _, nalu := range [][]byte{camera.format.SPS, camera.format.PPS, idr} {
		if !bytes.Contains(recovered.Payload, nalu) {
			t.Fatalf("missing NALU %x in recovered PS frame", nalu)
		}
	}
}

func TestRTSPVideoStallReconnectsWhileAudioContinues(t *testing.T) {
	const timeout = 300 * time.Millisecond
	camera, source, sub := startRecoveryCamera(t, timeout)
	idr := camera.units[2][0]
	start := time.Now()
	camera.video(t, 10, 0, idr)
	first := assertFirstKeyframePS(t, sub)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.After(3 * time.Second)
	var seq uint16
	var lastAudio time.Time
	for {
		select {
		case <-ticker.C:
			camera.audioPacket(t, seq)
			seq++
		case <-camera.playing:
			if time.Since(start) < timeout || lastAudio.Sub(start) < timeout/2 || source.Snapshot().Retries != 1 {
				t.Fatal("expected a single reconnect after video timeout with active audio")
			}
			camera.video(t, 11, 1, idr)
		case frame := <-sub.C:
			frame.Release()
			if !frame.Marker {
				lastAudio = time.Now()
				continue
			}
			if !frame.Random || !frame.Discontinuity || frame.Timestamp90k <= first.Timestamp90k {
				t.Fatal("video did not resume at a keyframe on the existing timeline")
			}
			return
		case <-deadline:
			t.Fatal("video never resumed while audio continued")
		}
	}
}

func TestRTSPLongInitialGOPAndParameterOnlyPackets(t *testing.T) {
	const timeout = 300 * time.Millisecond
	camera, source, sub := startRecoveryCamera(t, timeout)
	for i := range 8 {
		camera.video(t, uint16(10+i), uint32(i), camera.units[1][0])
		time.Sleep(timeout / 5)
	}
	if source.Snapshot().Retries != 0 || len(sub.C) > 0 {
		t.Fatal("long GOP caused reconnect or forwarded predictive pictures before first IDR")
	}
	camera.video(t, 18, 8, camera.units[2][0])
	assertFirstKeyframePS(t, sub)
	camera.video(t, 19, 9, camera.format.SPS)
	camera.video(t, 20, 10, camera.format.PPS)
	camera.video(t, 21, 11, camera.units[1][0])
	if frame := readPSFrame(t, sub); !bytes.Contains(frame.Payload, camera.units[1][0]) || frame.Random {
		t.Fatal("standalone SPS/PPS advanced output or interrupted video")
	}
}

func TestRTSPNoInitialVideoWithAudio(t *testing.T) {
	camera, _, sub := startRecoveryCamera(t, 300*time.Millisecond)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.After(3 * time.Second)
	var seq uint16
	for {
		select {
		case <-ticker.C:
			camera.audioPacket(t, seq)
			seq++
		case <-camera.playing:
			camera.video(t, 1, 0, camera.units[2][0])
			assertFirstKeyframePS(t, sub)
			return
		case <-timeout:
			t.Fatal("audio-only input prevented first-frame recovery")
		}
	}
}

func TestVideoSequenceHandlesSSRCSwitch(t *testing.T) {
	var sequence rtpSequence
	pkt := &rtp.Packet{Header: rtp.Header{SSRC: 77, SequenceNumber: 110}}
	if gap, lost := sequence.observe(pkt); gap || lost != 0 {
		t.Fatal("first packet flagged as gap")
	}
	pkt.SSRC++
	pkt.SequenceNumber++
	if gap, lost := sequence.observe(pkt); !gap || lost != 0 {
		t.Fatal("missed source change with continuous sequence")
	}
	pkt.SequenceNumber++
	if gap, lost := sequence.observe(pkt); gap || lost != 0 {
		t.Fatal("new stream did not recover")
	}
}
