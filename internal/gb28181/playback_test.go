package gb28181

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"net"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"

	"streambridge/internal/media"
)

var playbackSoak = flag.Duration("playback-soak", 0, "repeat local SIP playback at 20 calls/s and sample the live heap")

// MaxSessions=1 makes the very next INVITE fail if any TCP reservation or
// UDP subscription from the previous call is still held.
func TestRepeatedPlayback(t *testing.T) {
	if *playbackSoak < 0 {
		t.Fatal("negative playback duration")
	}
	udp := listenUDPAt(t, 0)
	defer udp.Close()
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 4, MaxSessions: 1})
	p := startPlatformWithFanout(t, 0, 2*time.Second, fanout)
	// Keep registration out of the media test's SIP response stream.
	reg := p.read(t).(*sip.Request)
	ok := sip.NewResponseFromRequest(reg, 200, "OK", nil)
	settle := max(sip.Timer_J, sip.Timer_L) + time.Second
	lease := 2 * ((*playbackSoak+settle)/time.Second + 60)
	ok.AppendHeader(sip.NewHeader("Expires", strconv.FormatInt(int64(lease), 10)))
	p.send(t, ok)
	mux, err := media.NewProgramMuxer(media.CodecH264, "")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	sample := func(calls int) {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		t.Logf("elapsed=%v calls=%d live_heap=%d KiB objects=%d goroutines=%d",
			time.Since(start).Round(time.Millisecond), calls, stats.HeapAlloc/1024, stats.HeapObjects, runtime.NumGoroutine())
	}
	calls := 0
	if *playbackSoak > 0 {
		sample(0)
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for time.Since(start) < *playbackSoak {
			<-ticker.C
			p.playOnce(t, mux, udp, tcp, calls)
			calls++
			if calls%200 == 0 {
				sample(calls)
			}
		}
		// UDP transactions remain available for SIP retransmission. Compare
		// with the idle process after their real timers have elapsed.
		time.Sleep(settle)
		sample(calls)
	} else {
		for ; calls < 24; calls++ {
			p.playOnce(t, mux, udp, tcp, calls)
		}
	}
	p.cancel()
	p.register(t) // reply to the gateway's deregistration
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
		t.Fatal("media workers did not exit on shutdown")
	}
	if got := p.manager.targets[0].videoFrames.Load(); got != uint64(calls)*3 || fanout.Overflows() != 0 {
		t.Fatalf("completed %d frames for %d calls, overflows=%d", got, calls, fanout.Overflows())
	}
	if *playbackSoak > 0 {
		sample(calls)
	}
}

func (p *testPlatform) playOnce(t *testing.T, mux *media.ProgramMuxer, udp *net.UDPConn, tcp *net.TCPListener, call int) {
	t.Helper()
	tag := strconv.Itoa(call)
	if call%3 == 0 {
		p.invite(t, tag, sip.GenerateBranch(), udp)
	} else {
		invite := p.request(sip.INVITE, tag, "", sip.GenerateBranch(), 42)
		invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
		invite.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d TCP/RTP/AVP 96\r\na=setup:passive\r\na=rtpmap:96 PS/90000\r\ny=0100000011\r\n", tcp.Addr().(*net.TCPAddr).Port)))
		p.send(t, invite)
		p.expect(t, sip.INVITE, 100)
	}
	local, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, tag, local, sip.GenerateBranch(), 42))
	deadline := time.Now().Add(2 * time.Second)
	var conn net.Conn = udp
	if call%3 != 0 {
		if err := tcp.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		stream, err := tcp.AcceptTCP()
		if err != nil {
			t.Fatal(err)
		}
		defer stream.Close()
		conn = stream
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	for seq := range 3 {
		pts := int64(3*call+seq) * 3600
		nalu := []byte{0x41, byte(call >> 8), byte(call), byte(seq)}
		if seq == 0 {
			nalu[0] = 0x65
		}
		unit := media.AccessUnit{Codec: media.CodecH264, NALUs: [][]byte{nalu}, PTS90k: pts, DTS90k: pts, Random: seq == 0}
		if err := mux.MuxAndPublish(unit, p.fanout); err != nil {
			t.Fatal(err)
		}
		packet := readPlaybackPacket(t, conn, conn != udp)
		if packet.Timestamp != uint32(pts) || packet.SequenceNumber != uint16(seq) || packet.SSRC != 100000011 ||
			!packet.Marker || !bytes.HasSuffix(packet.Payload, nalu) {
			t.Fatalf("call %d frame %d: stale or corrupt PS/RTP", call, seq)
		}
	}
	if call%3 == 2 {
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	} else {
		p.send(t, p.request(sip.BYE, tag, local, sip.GenerateBranch(), 43))
		p.expect(t, sip.BYE, 200)
		if conn != udp {
			if _, err := conn.Read(make([]byte, 1)); err != io.EOF {
				t.Fatalf("call %d: expected TCP EOF after BYE, got %v", call, err)
			}
		}
	}
	for {
		r := p.manager.dialogs
		r.mu.Lock()
		dialogs := len(r.pending) + len(r.entries)
		r.mu.Unlock()
		a := p.manager.allocator
		a.mu.Lock()
		ports := len(a.allocated)
		a.mu.Unlock()
		if dialogs == 0 && ports == 0 && !p.fanout.Active() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("call %d retained %d dialogs, %d ports, active=%t", call, dialogs, ports, p.fanout.Active())
		}
		time.Sleep(time.Millisecond)
	}
}

func readPlaybackPacket(t *testing.T, conn net.Conn, tcp bool) rtp.Packet {
	t.Helper()
	buf := make([]byte, 1500)
	if tcp {
		var length uint16
		if err := binary.Read(conn, binary.BigEndian, &length); err != nil || int(length) > len(buf) {
			t.Fatalf("invalid TCP record length %d: %v", length, err)
		}
		buf = buf[:length]
		if _, err := io.ReadFull(conn, buf); err != nil {
			t.Fatal(err)
		}
	} else {
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		buf = buf[:n]
	}
	var packet rtp.Packet
	if err := packet.Unmarshal(buf); err != nil {
		t.Fatal(err)
	}
	return packet
}
