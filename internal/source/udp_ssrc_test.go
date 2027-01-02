package source

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/headers"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

// ServerStream always substitutes its own SSRC. Write through the negotiated
// UDP socket so sender changes reach the client's real reorder window.
type udpSenderCamera struct {
	*recoveryCamera
	socket               *net.UDPConn
	videoAddr, audioAddr net.UDPAddr
}

func (c *udpSenderCamera) OnSetup(ctx *gortsplib.ServerHandlerOnSetupCtx) (*base.Response, *gortsplib.ServerStream, error) {
	var transport headers.Transport
	if err := transport.Unmarshal(ctx.Request.Header["Transport"]); err != nil || transport.ClientPorts == nil {
		return &base.Response{StatusCode: base.StatusBadRequest}, nil, fmt.Errorf("missing client ports")
	}
	addr := net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: transport.ClientPorts[0]}
	if strings.HasSuffix(ctx.Request.URL.Path, "trackID=0") {
		c.videoAddr = addr
	} else {
		c.audioAddr = addr
	}
	return c.rtspFixture.OnSetup(ctx)
}

func startUDPSenderCamera(t *testing.T) (*udpSenderCamera, *RTSPSource, media.Subscriber) {
	t.Helper()
	camera := &udpSenderCamera{recoveryCamera: &recoveryCamera{playing: make(chan struct{}, 1)}}
	url, _ := startRTSPFixture(t, func(t *testing.T, server *gortsplib.Server) {
		enableFixtureUDP(t, server)
		camera.rtspFixture = server.Handler.(*rtspFixture)
		server.Handler = camera
		listen := server.ListenPacket
		server.ListenPacket = func(network, addr string) (net.PacketConn, error) {
			conn, err := listen(network, addr)
			if err == nil && addr == server.UDPRTPAddress {
				camera.socket = conn.(*net.UDPConn)
			}
			return conn, err
		}
	})
	source := &RTSPSource{URL: url, Transport: "udp", Fanout: media.NewFanout(128)}
	ctx, cancel := context.WithCancel(t.Context())
	sub := source.Fanout.Subscribe(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := source.runOnce(ctx, &sourceClock{}, false, nil)
		done <- err
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		sub.Stop()
		<-done
	})
	select {
	case <-camera.playing:
	case err := <-done:
		t.Fatalf("RTSP stopped before PLAY: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("no UDP PLAY")
	}
	return camera, source, sub
}

func (c *udpSenderCamera) packet(t *testing.T, pt uint8, ssrc uint32, seq uint16, ts uint32, marker bool, payload []byte) {
	t.Helper()
	packet := &rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: pt, SequenceNumber: seq, Timestamp: ts, SSRC: ssrc, Marker: marker}, Payload: payload}
	data, err := packet.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	addr := &c.videoAddr
	if pt == 8 {
		addr = &c.audioAddr
	}
	if _, err := c.socket.WriteToUDP(data, addr); err != nil {
		t.Fatal(err)
	}
}

func TestRTSPUDPSSRCChange(t *testing.T) {
	// gortsplib 5.7.1 can deliver immediately on a contiguous sequence
	// or a forward jump beyond the reorder window. Exercise both paths.
	for _, origin := range []uint16{1002, 19000} {
		t.Run(fmt.Sprint(origin), func(t *testing.T) {
			camera, source, sub := startUDPSenderCamera(t)
			idr, predictive := camera.units[2][0], camera.units[1][0]
			camera.packet(t, 96, 1, 1000, 0xfffff000, true, idr)
			assertFirstKeyframePS(t, sub)
			camera.packet(t, 8, 2, 1000, 0xffffff80, false, bytes.Repeat([]byte{0xd5}, 160))
			audio := readPSFrame(t, sub)
			camera.packet(t, 96, 1, 1001, 0xfffff000+3000, true, predictive)
			before := readPSFrame(t, sub)
			camera.packet(t, 96, 3, origin, 1234560000, true, idr)
			frame := assertFirstKeyframePS(t, sub)
			if step := frame.Timestamp90k - before.Timestamp90k; step == 0 || step > 9000 {
				t.Fatalf("video clock gap on new sender: %d", step)
			}
			camera.packet(t, 8, 2, 1001, 32, false, bytes.Repeat([]byte{0xd6}, 160))
			if got := readPSFrame(t, sub); got.Marker || got.Timestamp90k-audio.Timestamp90k != 1800 {
				t.Fatal("audio clock interrupted by video sender change")
			}
			camera.packet(t, 8, 4, origin, 3456700000, false, bytes.Repeat([]byte{0xd7}, 160))
			if got := readPSFrame(t, sub); got.Marker || !bytes.HasSuffix(got.Payload, bytes.Repeat([]byte{0xd7}, 160)) || got.Timestamp90k-audio.Timestamp90k < 3600 {
				t.Fatal("missing audio after sender change")
			}
			camera.packet(t, 96, 3, origin+1, 1234563000, true, predictive)
			if got := readPSFrame(t, sub); !got.Marker || got.Random || got.Timestamp90k-frame.Timestamp90k != 3000 {
				t.Fatal("new audio sender interrupted video")
			}
			if lost := source.Snapshot().LostPackets; lost != 0 {
				t.Fatalf("independent sender sequence origins counted as %d losses", lost)
			}
			camera.packet(t, 96, 3, origin+100, 1234860000, true, idr)
			assertFirstKeyframePS(t, sub)
			if lost := source.Snapshot().LostPackets; lost != 98 {
				t.Fatalf("missing real loss after SSRC change: %d", lost)
			}
		})
	}
}

func TestRTSPUDPSSRCRejoinAfterBackwardSequence(t *testing.T) {
	camera, source, sub := startUDPSenderCamera(t)
	idr, predictive := camera.units[2][0], camera.units[1][0]
	camera.packet(t, 96, 1, 1001, 1234500000, true, idr)
	assertFirstKeyframePS(t, sub)
	// A lower sequence origin can be held back for 64 packets before
	// reaching the application on 5.7.1. Check recovery on an intact IDR
	// at that boundary without assuming earlier packets were delivered.
	for i := range 64 {
		camera.packet(t, 96, 2, 100+uint16(i), uint32(i)*3000, true, predictive)
	}
	camera.packet(t, 96, 2, 164, 64*3000, true, idr)
	recovered := assertFirstKeyframePS(t, sub)
	camera.packet(t, 96, 2, 165, 65*3000, true, predictive)
	if next := readPSFrame(t, sub); !next.Marker || next.Random || next.Timestamp90k-recovered.Timestamp90k != 3000 || source.Snapshot().LostPackets != 0 {
		t.Fatal("new sender failed to resume after backward sequence origin")
	}
}

func TestRTSPUDPClockRestartAudio(t *testing.T) {
	camera, source, ps := startUDPSenderCamera(t)
	units, ok := source.Fanout.SubscribeUnits(t.Context())
	if !ok {
		t.Fatal("no encoded units")
	}
	defer units.Stop()
	camera.packet(t, 96, 1, 600, 90000, true, camera.units[2][0])
	assertFirstKeyframePS(t, ps)
	readPSFrame(t, units)
	var previous int64
	for i, ts := range []uint32{80_000_000, 80_000_160, 80_000_320, 0, 160, 320, 480} {
		data := bytes.Repeat([]byte{byte(i + 1)}, 160)
		camera.packet(t, 8, 2, uint16(65533+i), ts, false, data)
		au := readPSFrame(t, units)
		if au.Unit == nil || !au.Unit.IsAudio() || !bytes.Equal(au.Unit.Payload, data) {
			t.Fatalf("wrong audio at %d", i)
		}
		if step := au.Unit.PTS90k - previous; i > 0 && (step < 1800 || step > 9000) {
			t.Fatalf("audio AU %d PTS %d -> %d (step %d)", i, previous, au.Unit.PTS90k, step)
		}
		previous = au.Unit.PTS90k
		if frame := readPSFrame(t, ps); frame.Marker || frame.Timestamp90k != uint32(previous) || !bytes.HasSuffix(frame.Payload, data) {
			t.Fatalf("wrong PS audio %d", i)
		}
	}
	camera.packet(t, 96, 1, 601, 93000, true, camera.units[1][0])
	if frame := readPSFrame(t, ps); !frame.Marker || frame.Random || frame.Discontinuity || frame.Timestamp90k != 3000 || source.Snapshot().LostPackets != 0 {
		t.Fatal("audio reset interrupted video or counted as packet loss")
	}
}

func TestRTSPUDPReorderedFragmentAndAudioLossAcrossWrap(t *testing.T) {
	camera, source, ps := startUDPSenderCamera(t)
	idr, predictive := camera.units[2][0], camera.units[1][0]
	videoTS, audioTS := uint32(0xffffe800), uint32(0xffffff80)
	videoSeq, audioSeq := uint16(65532), uint16(65533)
	camera.packet(t, 96, 1, videoSeq, videoTS, true, idr)
	assertFirstKeyframePS(t, ps)
	writeAudio := func(index int) {
		t.Helper()
		camera.packet(t, 8, 2, audioSeq+uint16(index), audioTS+uint32(index)*160, false, bytes.Repeat([]byte{byte(index)}, 160))
	}
	writeAudio(0)
	firstAudio := readPSFrame(t, ps).Timestamp90k
	checkAudio := func(index int) {
		t.Helper()
		frame := readPSFrame(t, ps)
		if frame.Marker || frame.Timestamp90k-firstAudio != uint32(index)*1800 || !bytes.HasSuffix(frame.Payload, bytes.Repeat([]byte{byte(index)}, 160)) {
			t.Fatalf("audio %d: wrong content or PTS %d", index, frame.Timestamp90k)
		}
	}
	start := []byte{0x5c, 0x81, predictive[1], predictive[2]}
	middle := []byte{0x5c, 0x01, predictive[3], predictive[4]}
	for i := 1; i <= 64; i++ {
		// Advance the fixture's four-bit frame_num and six-bit POC LSB.
		// Repeating one P slice would instead signal reordered pictures.
		start[2] = predictive[1]&0xfe | byte(i>>3)&1
		start[3] = byte(i)<<5 | byte(i)&31
		// The marker arrives first, twice. The start arrives last.
		ts := videoTS + uint32(i)*3600
		end := []byte{0x5c, 0x41, predictive[5], byte(i)}
		camera.packet(t, 96, 1, videoSeq+3, ts, true, end)
		camera.packet(t, 96, 1, videoSeq+3, ts, true, end)
		camera.packet(t, 96, 1, videoSeq+2, ts, false, middle)
		camera.packet(t, 96, 1, videoSeq+1, ts, false, start)
		videoSeq += 3
		frame := readPSFrame(t, ps)
		picture := []byte{predictive[0], start[2], start[3], predictive[3], predictive[4], predictive[5], byte(i)}
		if !frame.Marker || frame.Random || frame.Discontinuity || frame.Timestamp90k != uint32(i)*3600 || !bytes.HasSuffix(frame.Payload, picture) {
			t.Fatalf("reordered video %d: wrong content or PTS %d", i, frame.Timestamp90k)
		}
		writeAudio(2 * i)
		writeAudio(2 * i)
		writeAudio(2*i - 1)
		checkAudio(2*i - 1)
		checkAudio(2 * i)
	}
	if lost := source.Snapshot().LostPackets; lost != 0 {
		t.Fatalf("reordering counted %d losses", lost)
	}
	// Skip audio 129. At the window boundary 64 packets are released.
	for i := 130; i <= 193; i++ {
		writeAudio(i)
	}
	for i := 130; i <= 193; i++ {
		checkAudio(i)
	}
	videoSeq++
	camera.packet(t, 96, 1, videoSeq, videoTS+65*3600, true, predictive)
	if f := readPSFrame(t, ps); !f.Marker || f.Random || f.Discontinuity || f.Timestamp90k != 65*3600 || source.Snapshot().LostPackets != 1 {
		t.Fatal("one lost audio packet interrupted predictive video")
	}
	// Lose the middle of the next FU. The RTP reorderer releases the
	// tail, 62 dependent frames and the next IDR in one burst.
	videoSeq++
	camera.packet(t, 96, 1, videoSeq, videoTS+66*3600, false, start)
	camera.packet(t, 96, 1, videoSeq+2, videoTS+66*3600, true, []byte{0x5c, 0x41, 0xff})
	for i := uint16(3); i <= 64; i++ {
		camera.packet(t, 96, 1, videoSeq+i, videoTS+uint32(64+i)*3600, true, predictive)
	}
	camera.packet(t, 96, 1, videoSeq+65, videoTS+129*3600, true, idr)
	recovered := assertFirstKeyframePS(t, ps)
	for _, nalu := range [][]byte{camera.format.SPS, camera.format.PPS, idr} {
		if !bytes.Contains(recovered.Payload, nalu) {
			t.Fatal("missing recovery parameter or IDR")
		}
	}
	camera.packet(t, 96, 1, videoSeq+66, videoTS+130*3600, true, predictive)
	if next := readPSFrame(t, ps); recovered.Timestamp90k != 129*3600 || next.Random || next.Timestamp90k != 130*3600 || source.Snapshot().LostPackets != 2 {
		t.Fatal("broken FU leaked, swallowed the next IDR or distorted the loss count")
	}
}
