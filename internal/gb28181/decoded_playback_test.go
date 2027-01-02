package gb28181

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"
	"github.com/emiago/sipgo/sip"

	"streambridge/internal/media"
)

const (
	playbackGOP   = 50
	playbackStep  = 40 * time.Millisecond
	playbackTicks = 3600 // 25 fps, 90 kHz
)

func playbackFFmpeg(t *testing.T, ff string, input []byte, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ff, append([]string{"-v", "error", "-xerror", "-threads", "2"}, args...)...)
	cmd.Stdin = bytes.NewReader(input)
	var diagnostic bytes.Buffer
	cmd.Stderr = &diagnostic
	out, err := cmd.Output()
	if err != nil {
		if strings.Contains(diagnostic.String(), "Unknown encoder 'libx264'") || strings.Contains(diagnostic.String(), "No such filter: 'testsrc2'") {
			t.Skip("FFmpeg needs libx264 and testsrc2")
		}
		t.Fatalf("FFmpeg: %v: %s", err, diagnostic.String())
	}
	return out
}

// Decode independently for every call. A decoder retaining its parameter
// sets or reference pictures across calls would hide a bad first frame.
func playbackPictures(t *testing.T, ff, format string, data []byte) []string {
	t.Helper()
	return playbackPicturesAtRate(t, ff, format, data, 0)
}

func playbackPicturesAtRate(t *testing.T, ff, format string, data []byte, fps int) []string {
	t.Helper()
	args := []string{"-f", format, "-i", "pipe:0", "-map", "0:v:0", "-vsync", "0", "-threads", "1"}
	step := 1
	if fps > 0 {
		// The PS demuxer may guess 305/12 fps even with a steady 25 fps
		// presentation clock. Check every original 90 kHz interval, shifting
		// only the origin (raw AVC can start at -1 on FFmpeg 4.4).
		args = append([]string{"-copyts"}, args...)
		args = append(args, "-vf", "setpts=PTS-STARTPTS", "-enc_time_base", "1:90000")
		step = 90000 / fps
	}
	out := playbackFFmpeg(t, ff, data, append(args, "-f", "framemd5", "pipe:1")...)
	var hashes []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, ",")
		timestamp := strconv.Itoa(len(hashes) * step)
		if len(fields) < 6 || strings.TrimSpace(fields[1]) != timestamp || strings.TrimSpace(fields[2]) != timestamp {
			t.Fatalf("%s frame %d: expected decoded timestamp %s, got %s", format, len(hashes), timestamp, line)
		}
		hashes = append(hashes, strings.TrimSpace(fields[5]))
	}
	return hashes
}

func playbackSample(t *testing.T, ff, size string, count int) ([]media.AccessUnit, []string) {
	t.Helper()
	raw := playbackFFmpeg(t, ff, nil, "-f", "lavfi", "-i", "testsrc2=size="+size+":rate=25",
		"-frames:v", strconv.Itoa(count), "-c:v", "libx264", "-profile:v", "main", "-threads", "2", "-preset", "veryfast",
		"-b:v", "2350k", "-g", strconv.Itoa(playbackGOP), "-bf", "0", "-x264-params", "aud=1:repeat-headers=1:scenecut=0", "-f", "h264", "pipe:1")
	hashes := playbackPictures(t, ff, "h264", raw)
	var units []media.AccessUnit
	// Drop the input AUD as source.videoTrack does before PS muxing.
	for len(raw) > 0 {
		n := bytes.Index(raw[4:], []byte{0, 0, 0, 1, 9})
		if n < 0 {
			n = len(raw)
		} else {
			n += 4
		}
		var au h264.AnnexB
		if err := au.Unmarshal(raw[:n]); err != nil || len(au) < 2 || au[0][0]&31 != 9 {
			t.Fatalf("invalid AVC sample at %d: %v", len(units), err)
		}
		random := h264.IsRandomAccess(au)
		if random != (len(units)%playbackGOP == 0) {
			t.Fatalf("unexpected GOP at %d", len(units))
		}
		if random && (len(au) < 4 || au[1][0]&31 != 7 || au[2][0]&31 != 8) {
			t.Fatalf("keyframe %d lacks SPS and PPS", len(units))
		}
		units = append(units, media.AccessUnit{Codec: media.CodecH264, Random: random, NALUs: au[1:]})
		raw = raw[n:]
	}
	if len(hashes) != count || len(units) != count {
		t.Fatalf("generated %d units and %d pictures, want %d", len(units), len(hashes), count)
	}
	return units, hashes
}

func playbackSampleH265(t *testing.T, ff, size string, count int) ([]media.AccessUnit, []string) {
	t.Helper()
	raw := playbackFFmpeg(t, ff, nil, "-f", "lavfi", "-i", "testsrc2=size="+size+":rate=25",
		"-frames:v", strconv.Itoa(count), "-an", "-c:v", "libx265", "-profile:v", "main",
		"-pix_fmt", "yuv420p", "-threads", "1", "-preset", "ultrafast",
		"-g", "25", "-bf", "0",
		"-x265-params", "aud=1:repeat-headers=1:scenecut=0:open-gop=0:keyint=25:min-keyint=25:pools=1:frame-threads=1:log-level=error",
		"-f", "hevc", "pipe:1")
	hashes := playbackPictures(t, ff, "hevc", raw)
	var accessUnits [][][]byte
	current := make([][]byte, 0, 8)
	for _, nalu := range playbackAnnexBNALUs(t, raw) {
		if len(nalu) < 2 {
			t.Fatal("HEVC sample contains a truncated NAL unit")
		}
		typ := h265.NALUType((nalu[0] >> 1) & 0x3f)
		if typ == h265.NALUType_AUD_NUT {
			if len(current) > 0 {
				accessUnits = append(accessUnits, current)
			}
			current = make([][]byte, 0, 8)
			continue
		}
		current = append(current, nalu)
	}
	if len(current) > 0 {
		accessUnits = append(accessUnits, current)
	}
	if len(hashes) != count || len(accessUnits) != count {
		t.Fatalf("generated %d HEVC units and %d pictures, want %d", len(accessUnits), len(hashes), count)
	}

	units := make([]media.AccessUnit, 0, count)
	for index, nalus := range accessUnits {
		random := h265.IsRandomAccess(nalus)
		if random != (index%25 == 0) {
			t.Fatalf("unexpected HEVC GOP boundary at frame %d", index)
		}
		if random {
			var parameterSets [3]bool
			for _, nalu := range nalus {
				typ := h265.NALUType((nalu[0] >> 1) & 0x3f)
				switch typ {
				case h265.NALUType_VPS_NUT:
					parameterSets[0] = true
				case h265.NALUType_SPS_NUT:
					parameterSets[1] = true
				case h265.NALUType_PPS_NUT:
					parameterSets[2] = true
				}
			}
			if !parameterSets[0] || !parameterSets[1] || !parameterSets[2] {
				t.Fatalf("HEVC keyframe %d lacks VPS, SPS, or PPS", index)
			}
		}
		units = append(units, media.AccessUnit{Codec: media.CodecH265, Random: random, NALUs: nalus})
	}
	return units, hashes
}

func playbackAnnexBNALUs(t *testing.T, stream []byte) [][]byte {
	t.Helper()
	var nalus [][]byte
	for position := 0; position < len(stream); {
		delimiter := bytes.Index(stream[position:], []byte{0, 0, 1})
		if delimiter < 0 {
			t.Fatalf("invalid Annex-B stream at byte %d: start code missing", position)
		}
		start := position + delimiter + 3
		next := bytes.Index(stream[start:], []byte{0, 0, 1})
		end := len(stream)
		if next >= 0 {
			end = start + next
			if end > start && stream[end-1] == 0 {
				end--
			}
		}
		if end > start {
			nalus = append(nalus, stream[start:end])
		}
		if next < 0 {
			break
		}
		position = start + next
	}
	if len(nalus) == 0 {
		t.Fatal("Annex-B stream contains no NAL units")
	}
	return nalus
}

type playbackCapture struct {
	conn                 net.Conn
	tcp                  bool
	seq                  uint16
	ps                   []byte
	first                int
	timestampOffset      uint32
	timestampOffsetSet   bool
	inferTimestampOffset bool
}

// Each video AU ends with one marked packet. The two following 20 ms
// G.711 packets are unmarked and advance the same RTP sequence counter.
func (c *playbackCapture) receive(t *testing.T, pts uint32) time.Time {
	t.Helper()
	if err := c.conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	read := func(timestamp uint32) bool {
		t.Helper()
		pkt := readPlaybackPacket(t, c.conn, c.tcp)
		if c.inferTimestampOffset && !c.timestampOffsetSet {
			c.timestampOffset = pkt.Timestamp - timestamp
			c.timestampOffsetSet = true
		}
		wantTimestamp := timestamp + c.timestampOffset
		delta := int64(int32(pkt.Timestamp - wantTimestamp))
		timestampMatches := pkt.Timestamp == wantTimestamp
		if delta < 0 {
			delta = -delta
		}
		if c.inferTimestampOffset && delta <= 180 {
			timestampMatches = true
		}
		if pkt.SSRC != 100000011 || pkt.PayloadType != 96 || pkt.SequenceNumber != c.seq || !timestampMatches {
			t.Fatalf("expected seq=%d ts=%d, got %+v", c.seq, timestamp, pkt.Header)
		}
		c.seq++
		c.ps = append(c.ps, pkt.Payload...)
		return pkt.Marker
	}
	for !read(pts) {
	}
	arrived := time.Now()
	if read(pts) || read(pts+1800) {
		t.Fatal("audio marked as video")
	}
	return arrived
}

// Opt in to wall-clock pacing and a larger synthetic input
// size with STREAMBRIDGE_TEST_PLAYBACK=1. The default keeps every timestamp
// and RTP packet check but accelerates the synthetic source for ordinary CI.
func TestDecodedPlayback(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	live := os.Getenv("STREAMBRIDGE_TEST_PLAYBACK") == "1"
	size, frames := "320x240", 16
	type join struct {
		tcp           bool
		offset, delay int // frames from GOP start to INVITE, then to ACK
	}
	joins := []join{{false, 1, 2}, {true, 47, 6}, {true, 19, 3}, {false, 48, 1}}
	if live {
		size, frames = "1280x960", 60
		joins = append(joins, join{true, 31, 25}, join{false, 18, 5}, join{true, 45, 4}, join{true, 5, 7})
	}
	units, reference := playbackSample(t, ff, size, 2*playbackGOP+frames)
	udp := listenUDPAt(t, 0)
	defer udp.Close()
	if err := udp.SetReadBuffer(1 << 20); err != nil {
		t.Fatal(err)
	}
	tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer tcp.Close()
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 192, MaxSessions: 1})
	p := startPlatformWithFanout(t, 0, 2*time.Second, fanout)
	registered := sip.NewResponseFromRequest(p.read(t).(*sip.Request), 200, "OK", nil)
	registered.AppendHeader(sip.NewHeader("Expires", "600"))
	p.send(t, registered)
	mux, err := media.NewProgramMuxer(media.CodecH264, media.CodecG711A)
	if err != nil {
		t.Fatal(err)
	}
	// Keep the muxer running across calls, including the initial GOP. The
	// first call also crosses the 32-bit RTP and 33-bit PS timestamp wraps.
	base := int64(((1<<33)/playbackTicks - playbackGOP - 3) * playbackTicks)
	alaw := bytes.Repeat([]byte{0xd5}, 160)
	emit := func(index int) {
		t.Helper()
		u := units[index]
		u.PTS90k = base + int64(index)*playbackTicks
		u.DTS90k = u.PTS90k
		if err := mux.MuxAndPublish(u, fanout); err != nil {
			t.Fatal(err)
		}
		for j := range 2 {
			pts := u.PTS90k + int64(j)*1800
			audio := media.AccessUnit{Codec: media.CodecG711A, Payload: alaw, PTS90k: pts, DTS90k: pts}
			if err := mux.MuxAndPublish(audio, fanout); err != nil {
				t.Fatal(err)
			}
		}
	}
	var captures []playbackCapture
	var longestGap, longestWait time.Duration
	for call, j := range joins {
		for index := range j.offset {
			emit(index)
		}
		tag := "motion-" + strconv.Itoa(call)
		if !j.tcp {
			p.invite(t, tag, sip.GenerateBranch(), udp)
		} else {
			req := p.request(sip.INVITE, tag, "", sip.GenerateBranch(), 42)
			req.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
			req.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d TCP/RTP/AVP 96\r\na=setup:passive\r\na=rtpmap:96 PS/90000\r\ny=0100000011\r\n", tcp.Addr().(*net.TCPAddr).Port)))
			p.send(t, req)
			p.expect(t, sip.INVITE, 100)
		}
		local, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
		start := time.Now()
		for index := range j.delay {
			emit(j.offset + index)
			if live {
				time.Sleep(time.Until(start.Add(time.Duration(index+1) * playbackStep)))
			}
		}
		if live && time.Duration(j.delay)*playbackStep > sip.T1 {
			repeated, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
			if repeated != local {
				t.Fatal("2xx retransmission changed the dialog tag")
			}
		}
		if j.tcp && fanout.Active() {
			t.Fatal("TCP queued pictures during delayed ACK")
		}
		acked := time.Now()
		p.send(t, p.request(sip.ACK, tag, local, sip.GenerateBranch(), 42))
		var conn net.Conn = udp
		if j.tcp {
			if err := tcp.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			conn, err = tcp.AcceptTCP()
			if err != nil {
				t.Fatal(err)
			}
		}
		joined := j.offset + j.delay
		first := (joined + playbackGOP - 1) / playbackGOP * playbackGOP
		capture := playbackCapture{conn: conn, tcp: j.tcp, first: first}
		var wait, gap time.Duration
		var last time.Time
		for i := joined; i < first+frames; i++ {
			if live {
				time.Sleep(time.Until(acked.Add(time.Duration(i-joined) * playbackStep)))
			}
			emit(i)
			if i < first {
				continue
			}
			now := capture.receive(t, uint32(base+int64(i)*playbackTicks))
			if i == first {
				wait = now.Sub(acked)
				key := units[i].NALUs
				if !units[i].Random || !bytes.Contains(capture.ps, []byte{0, 0, 1, 0xbc}) ||
					!bytes.Contains(capture.ps, key[0]) || !bytes.Contains(capture.ps, key[1]) {
					t.Fatalf("call %d: first picture missing PSM, SPS or PPS", call)
				}
			} else {
				gap = max(gap, now.Sub(last))
			}
			last = now
		}
		p.send(t, p.request(sip.BYE, tag, local, sip.GenerateBranch(), 43))
		p.expect(t, sip.BYE, 200)
		if j.tcp {
			conn.Close()
		}
		if fanout.Active() || p.manager.Snapshot().Sources[0].Sessions != 0 {
			t.Fatalf("call %d: active session after BYE", call)
		}
		longestWait, longestGap = max(longestWait, wait), max(longestGap, gap)
		captures = append(captures, capture)
		base += int64(len(units)) * playbackTicks
		t.Logf("call=%d tcp=%t INVITE at frame=%d ACK delay=%s waiting=%d frames first IDR=%s longest gap=%s packets=%d", call, j.tcp, j.offset, acked.Sub(start), first-joined, wait, gap, capture.seq)
	}
	p.cancel()
	p.register(t)
	// Defer decoding until after all the rapid BYE/INVITE pairs so FFmpeg
	// startup cannot give a leaked dialog extra time to go away.
	for i, capture := range captures {
		first := capture.first
		hashes := playbackPictures(t, ff, "mpeg", capture.ps)
		if !slices.Equal(hashes, reference[first:first+frames]) {
			t.Fatalf("call %d: decoded %d/%d frames, pictures did not match the reference in order", i, len(hashes), frames)
		}
		for k := 1; k < len(hashes); k++ {
			if hashes[k] == hashes[k-1] {
				t.Fatalf("call %d: frozen picture at frame %d", i, k)
			}
		}
	}
	target := p.manager.Snapshot().Sources[0].Targets[0]
	if target.Confirmed != uint64(len(joins)) || target.VideoFrames != uint64(len(joins)*frames) || target.ACKTimeouts+target.MediaErrors+fanout.Overflows() != 0 {
		t.Fatalf("unexpected counters: %+v overflows=%d", target, fanout.Overflows())
	}
	t.Logf("H.264 %s 25 fps GOP 50 + G.711 A-law, paced=%t, decoded %d matching frames, frozen calls 0/%d, longest ACK-to-IDR %s, max interarrival %s", size, live, len(joins)*frames, len(joins), longestWait, longestGap)
}

func TestDecodedPlaybackH265(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	encoders := exec.Command(ff, "-hide_banner", "-encoders")
	var encoderList bytes.Buffer
	encoders.Stdout = &encoderList
	encoders.Stderr = &encoderList
	if err := encoders.Run(); err != nil || !bytes.Contains(encoderList.Bytes(), []byte("libx265")) {
		t.Skip("FFmpeg libx265 encoder unavailable")
	}

	const gop = 25
	const framesPerCall = 16
	units, reference := playbackSampleH265(t, ff, "320x240", 2*gop+framesPerCall)
	udp := listenUDPAt(t, 0)
	defer udp.Close()
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 96, MaxSessions: 1})
	p := startPlatformWithFanout(t, 0, 2*time.Second, fanout)
	registered := sip.NewResponseFromRequest(p.read(t).(*sip.Request), 200, "OK", nil)
	registered.AppendHeader(sip.NewHeader("Expires", "600"))
	p.send(t, registered)
	mux, err := media.NewProgramMuxer(media.CodecH265, media.CodecG711U)
	if err != nil {
		t.Fatal(err)
	}
	base := int64(((1<<33)/playbackTicks - gop - 3) * playbackTicks)
	mulaw := bytes.Repeat([]byte{0xff}, 160)
	emit := func(index int) {
		t.Helper()
		u := units[index]
		u.PTS90k = base + int64(index)*playbackTicks
		u.DTS90k = u.PTS90k
		if err := mux.MuxAndPublish(u, fanout); err != nil {
			t.Fatal(err)
		}
		for packet := range 2 {
			pts := u.PTS90k + int64(packet)*1800
			audio := media.AccessUnit{Codec: media.CodecG711U, Payload: mulaw, PTS90k: pts, DTS90k: pts}
			if err := mux.MuxAndPublish(audio, fanout); err != nil {
				t.Fatal(err)
			}
		}
	}

	type join struct {
		offset int
		delay  int
	}
	joins := []join{{offset: 1, delay: 2}, {offset: 23, delay: 3}, {offset: 4, delay: 1}, {offset: 22, delay: 1}}
	captures := make([]playbackCapture, 0, len(joins))
	for call, joined := range joins {
		for index := range joined.offset {
			emit(index)
		}
		tag := "hevc-motion-" + strconv.Itoa(call)
		p.invite(t, tag, sip.GenerateBranch(), udp)
		local, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
		first := (joined.offset + joined.delay + gop - 1) / gop * gop
		p.send(t, p.request(sip.ACK, tag, local, sip.GenerateBranch(), 42))
		capture := playbackCapture{conn: udp, first: first}
		for index := joined.offset + joined.delay; index < first+framesPerCall; index++ {
			emit(index)
			if index >= first {
				capture.receive(t, uint32(base+int64(index)*playbackTicks))
			}
		}
		p.send(t, p.request(sip.BYE, tag, local, sip.GenerateBranch(), 43))
		p.expect(t, sip.BYE, 200)
		if fanout.Active() || p.manager.Snapshot().Sources[0].Sessions != 0 {
			t.Fatalf("HEVC call %d remained active after BYE", call)
		}
		captures = append(captures, capture)
		base += int64(len(units)) * playbackTicks
	}
	p.cancel()
	p.register(t)
	for call, capture := range captures {
		first := capture.first
		hashes := playbackPictures(t, ff, "mpeg", capture.ps)
		if !slices.Equal(hashes, reference[first:first+framesPerCall]) {
			t.Fatalf("HEVC call %d decoded %d/%d pictures different from the reference", call, len(hashes), framesPerCall)
		}
		for index := 1; index < len(hashes); index++ {
			if hashes[index] == hashes[index-1] {
				t.Fatalf("HEVC call %d froze at decoded frame %d", call, index)
			}
		}
	}
	target := p.manager.Snapshot().Sources[0].Targets[0]
	if target.Confirmed != uint64(len(joins)) || target.VideoFrames != uint64(len(joins)*framesPerCall) || target.ACKTimeouts+target.MediaErrors+fanout.Overflows() != 0 {
		t.Fatalf("unexpected HEVC playback counters: %+v overflows=%d", target, fanout.Overflows())
	}
	t.Logf("H.265 Main 320x240/25 fps GOP=%d + G.711 μ-law: decoded %d matching moving frames across %d repeated calls, no frozen frames or queue overflow", gop, len(joins)*framesPerCall, len(joins))
}
