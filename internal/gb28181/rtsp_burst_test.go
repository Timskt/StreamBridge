package gb28181

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/source"
	"streambridge/internal/status"
)

// The two registrars share a gateway and camera. They have separate signaling
// ports, dialogs, TCP receive windows and independent decoders.
type burstPeer struct {
	*testPlatform
	tag, local  string
	listener    *net.TCPListener
	conn        *net.TCPConn
	reader      *bufio.Reader
	audio       []byte
	videoDTS    uint64
	seq         uint16
	ps          []byte
	first, last time.Time
	maxGap      time.Duration
}

func inviteBurstPeer(t *testing.T, platform *testPlatform, tag string, audio []byte) *burstPeer {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	invite := platform.request(sip.INVITE, tag, "", sip.GenerateBranch(), 42)
	invite.AppendHeader(sip.NewHeader("Content-Type", "application/sdp"))
	invite.SetBody([]byte(fmt.Sprintf("v=0\r\nc=IN IP4 127.0.0.1\r\nm=video %d TCP/RTP/AVP 96\r\na=setup:passive\r\na=rtpmap:96 PS/90000\r\ny=0100000011\r\n", listener.Addr().(*net.TCPAddr).Port)))
	platform.send(t, invite)
	platform.expect(t, sip.INVITE, 100)
	local, _ := platform.expect(t, sip.INVITE, 200).To().Params.Get("tag")
	return &burstPeer{testPlatform: platform, tag: tag, local: local, listener: listener, audio: audio}
}

func (p *burstPeer) ack(t *testing.T) {
	t.Helper()
	p.send(t, p.request(sip.ACK, p.tag, p.local, sip.GenerateBranch(), 42))
	if err := p.listener.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	conn, err := p.listener.AcceptTCP()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	p.conn, p.reader = conn, bufio.NewReaderSize(conn, 64<<10)
}

func (p *burstPeer) limitWindow(t *testing.T, target *targetState) {
	t.Helper()
	// The connected milestone is recorded after the sender installs tcp.
	deadline := time.Now().Add(time.Second)
	for {
		for _, call := range p.manager.Snapshot().Playbacks {
			if call.Target == target.cfg.ID && call.ConnectedMS != nil {
				sessions := p.manager.dialogs.sessionsForTarget(target)
				if len(sessions) != 1 {
					t.Fatal("missing live TCP session")
				}
				sender := sessions[0].writer.tcp.(*net.TCPConn)
				if err := sender.SetWriteBuffer(32 << 10); err != nil {
					t.Fatal(err)
				}
				if err := p.conn.SetReadBuffer(128 << 10); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("TCP dialog never became ready")
		}
		time.Sleep(time.Millisecond)
	}
}

// Read and check one whole PS access unit, even for a multi-megabyte IDR.
func (p *burstPeer) readUnit(video bool) (uint32, error) {
	if err := p.conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return 0, err
	}
	var pts uint32
	start := len(p.ps)
	for i := 0; ; i++ {
		packet, err := decodePlaybackPacket(p.reader, true)
		if err != nil {
			return 0, fmt.Errorf("%s: RTP read: %w", p.tag, err)
		}
		if i == 0 {
			pts = packet.Timestamp
		}
		if packet.SequenceNumber != p.seq || packet.Timestamp != pts || packet.PayloadType != 96 || packet.SSRC != 100000011 {
			return 0, fmt.Errorf("%s: incorrect RTP at seq=%d: %+v", p.tag, p.seq, packet.Header)
		}
		p.seq++
		p.ps = append(p.ps, packet.Payload...)
		if !video {
			if packet.Marker || !bytes.HasSuffix(packet.Payload, p.audio) {
				return 0, fmt.Errorf("%s: corrupted G.711 at seq=%d", p.tag, packet.SequenceNumber)
			}
			break
		}
		if packet.Marker {
			now := time.Now()
			if p.first.IsZero() {
				p.first = now
			} else {
				p.maxGap = max(p.maxGap, now.Sub(p.last))
			}
			p.last = now
			break
		}
	}
	// Verify the actual PS clocks in addition to the RTP envelope. The
	// muxer rounds to milliseconds and applies a 40 ms PES origin offset.
	id := byte(0xc0)
	if video {
		id = 0xe0
	}
	data := p.ps[start:]
	pos := bytes.Index(data, []byte{0, 0, 1, id})
	var pes mpeg2.PesPacket
	if pos < 0 || pes.Decode(codec.NewBitStream(data[pos:])) != nil || pes.Pts != (uint64(pts)/90+40)*90 {
		return 0, fmt.Errorf("%s: mismatched PES/RTP timestamps at PS offset %d", p.tag, start)
	}
	if video {
		if pes.Dts <= p.videoDTS || pes.Dts > pes.Pts {
			return 0, fmt.Errorf("%s: invalid PES PTS/DTS %d/%d after DTS %d", p.tag, pes.Pts, pes.Dts, p.videoDTS)
		}
		p.videoDTS = pes.Dts
	}
	return pts, nil
}

func (p *burstPeer) receive(t *testing.T, video bool) uint32 {
	t.Helper()
	pts, err := p.readUnit(video)
	if err != nil {
		t.Fatal(err)
	}
	return pts
}

func (p *burstPeer) bye(t *testing.T) {
	t.Helper()
	p.send(t, p.request(sip.BYE, p.tag, p.local, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	if err := p.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.reader.ReadByte(); err != io.EOF {
		t.Fatalf("%s: missing TCP EOF or unexpected extra data: %v", p.tag, err)
	}
	p.conn.Close()
	p.listener.Close()
}

// STREAMBRIDGE_TEST_PLAYBACK=1 enables wall-clock pacing plus the full 4K
// fixture. Short runs keep real SIP, RTSP, TCP flow control and decoding.
func TestRTSPBurstDualGBPlayback(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	live := os.Getenv("STREAMBRIDGE_TEST_PLAYBACK") == "1"
	sampleTCPPlayback(t, "before fixtures")
	for _, codec := range []media.Codec{media.CodecH264, media.CodecH265} {
		t.Run(string(codec)+"/burst", func(t *testing.T) {
			size := "320x240"
			if live {
				size = "3840x2160"
			}
			testBurstPlayback(t, ff, codec, size, 25, 25, live)
		})
		sampleTCPPlayback(t, "after burst")
		t.Run(string(codec)+"/long_gop", func(t *testing.T) {
			testBurstPlayback(t, ff, codec, "320x180", 5, 40, live)
		})
		sampleTCPPlayback(t, "after long GOP")
	}
}

const burstQueueBudget = 512 << 10

func burstPictures(t *testing.T, ff string, codec media.Codec, size string, fps, gop int) ([]media.AccessUnit, []string) {
	t.Helper()
	units, reference := playbackSampleBFramesSize(t, ff, codec, size, fps, 2*gop, 2, gop)
	if !hasReorderedTimestamps(units[:gop]) || !hasReorderedTimestamps(units[gop:]) {
		t.Fatal("fixture needs B pictures in both GOPs")
	}
	burst := fps == 25
	var natural, total, peakAU, window, peakWindow int
	windowFrames := fps / 5
	for i := range units {
		u := &units[i]
		if u.Random != (i%gop == 0) || !u.Random && u.Size() >= burstQueueBudget {
			t.Fatalf("unexpected keyframe or predictive size at frame %d: %d", i, u.Size())
		}
		natural += u.Size()
		if burst && u.Random {
			// Filler is a valid NALU. Even a highly compressible fixture must
			// exceed both the slow peer's window and the normal queue budget.
			addKeyframeFiller(u, (896+i/gop*640)<<10)
		}
		total += u.Size()
		peakAU = max(peakAU, u.Size())
		window += u.Size()
		if i >= windowFrames {
			window -= units[i-windowFrames].Size()
		}
		peakWindow = max(peakWindow, window)
	}
	mbps := float64(8*fps) / float64(1_000_000*len(units))
	t.Logf("%s %dfps GOP=%d: VBR %.3f Mbit/s, with IDR filler %.3f Mbit/s, peak over 200ms %.3f Mbit/s, max AU=%d bytes",
		size, fps, gop, float64(natural)*mbps, float64(total)*mbps, float64(peakWindow)*40/1e6, peakAU)
	return units, reference
}

func testBurstPlayback(t *testing.T, ff string, codec media.Codec, size string, fps, gop int, live bool) {
	t.Helper()
	units, reference := burstPictures(t, ff, codec, size, fps, gop)
	burst := fps == 25
	audioCodec, silence := media.CodecG711U, bytesOfMuLawSilence
	if codec == media.CodecH264 {
		audioCodec, silence = media.CodecG711A, bytesOfALawSilence
	}
	sampleTCPPlayback(t, "fixture")
	// The camera's synthetic send queue holds an entire rejected 8 MiB
	// access unit (~5,800 RTP packets). Gateway queues stay deliberately small.
	camera, address := startPlaybackRTSPCameraWithAudio(t, units[0], 8192, audioCodec)
	fanout := media.NewLimitedFanout(media.Limits{QueueSize: 16, QueueBytes: burstQueueBudget, MaxAge: 500 * time.Millisecond, MaxSessions: 2})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	input := &source.RTSPSource{ID: "camera", URL: address, Transport: "tcp", Fanout: fanout}
	done := make(chan error, 1)
	go func() { done <- input.Run(ctx) }()
	select {
	case <-camera.playStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("RTSP PLAY timed out")
	}
	first := startPlatformWithFanout(t, 0, 2*time.Second, fanout)
	first.register(t)
	second := &testPlatform{UDPConn: listenUDPAt(t, 0), gateway: first.gateway, manager: first.manager}
	defer second.Close()
	m := first.manager
	primary := m.targets[0].cfg
	secondary := primary
	secondary.ID, secondary.Server = "slow", second.LocalAddr().String()
	binding := Binding{ID: "camera", Fanout: fanout, Control: m.controller("camera"), Targets: []config.Platform{primary, secondary}}
	if err := m.ReplaceBindings([]Binding{binding}); err != nil {
		t.Fatal(err)
	}
	second.register(t)
	fast := inviteBurstPeer(t, first, primary.ID, silence)
	fast.ack(t)
	slow := inviteBurstPeer(t, second, secondary.ID, silence)
	if burst {
		slow.ack(t)
		slow.limitWindow(t, m.targets[1])
	}

	pairs := 25 / fps // two 20 ms G.711 packets per camera write
	slowSplit := runBurstReceivers(t, camera, fast, slow, units, gop, pairs, live)
	state := input.Snapshot()
	if state.Codec != string(codec) || fmt.Sprintf("%dx%d", state.Width, state.Height) != size || state.Depth != 8 || fanout.AudioCodec() != audioCodec {
		t.Fatalf("unexpected input metadata: %+v/%s", state.Video, fanout.AudioCodec())
	}
	var rejected uint64
	if !burst {
		rejected = 1
	}
	if camera.plays.Load() != 1 || state.VideoFrames != uint64(len(units)) || state.LostPackets != 0 || state.Retries != 0 ||
		state.OversizedAccessUnits != rejected || state.PSQueue.OversizedUnits != 0 || state.AUQueue.OversizedUnits != 0 {
		t.Fatalf("input: PLAY=%d video=%d loss=%d retry=%d rejected=%d", camera.plays.Load(), state.VideoFrames, state.LostPackets, state.Retries, state.OversizedAccessUnits)
	}
	t.Logf("PLAY=1, rejected=%d, %s %s %d bit", rejected, state.Codec, audioCodec, state.Depth)
	fast.bye(t)
	slow.bye(t)
	first.cancel()
	first.register(t)
	second.register(t)
	select {
	case <-first.done:
	case <-time.After(2 * time.Second):
		t.Fatal("SIP manager did not exit")
	}
	stop()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("RTSP source exit: %v", err)
	}
	deadline := time.Now().Add(time.Second)
	for camera.sessions.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	snapshot := m.Snapshot()
	if camera.sessions.Load() != 0 || fanout.Active() || fanout.PSQueueStats().QueuedFrames != 0 || snapshot.Sources[0].Sessions != 0 || len(snapshot.Playbacks) != 2 {
		t.Fatal("media or signaling resources retained after shutdown")
	}
	for _, row := range snapshot.Playbacks {
		checkBurstPlayback(t, row, primary.ID, gop, pairs, burst)
	}
	for _, stream := range []struct {
		name string
		ps   []byte
		want []string
	}{{"fast", fast.ps, reference}, {"recovered", slow.ps[slowSplit:], reference[gop:]}} {
		got := playbackPicturesAtRate(t, ff, "mpeg", stream.ps, fps)
		if !slices.Equal(got, stream.want) || len(slices.Compact(got)) != len(stream.want) {
			t.Fatalf("%s: decoded %d pictures, want %d distinct reference pictures in presentation order", stream.name, len(got), len(stream.want))
		}
	}
}

func injectOversizedBurst(camera *playbackRTSPCamera, units []media.AccessUnit, gop int) error {
	// Cross gortsplib's own per-NALU limit, then send an otherwise
	// valid IDR at the same timestamp followed by a predictive AU.
	// Both must be suppressed until the next independent picture.
	bad := media.AccessUnit{Codec: units[0].Codec}
	addKeyframeFiller(&bad, media.MaxAccessUnitSize+1)
	ts := uint32(units[gop].PTS90k) - 2
	for _, f := range []playbackRTSPFrame{
		{nalus: bad.NALUs, videoTimestamp: ts, noAudio: true},
		{nalus: units[0].NALUs, videoTimestamp: ts, noAudio: true},
		{nalus: units[1].NALUs, videoTimestamp: ts + 1, noAudio: true},
	} {
		if err := camera.publishFrame(f); err != nil {
			return err
		}
	}
	return nil
}

// The real-time source follows the media clock even when a receiver stops
// reading. Keep the accelerated fixture consumer-paced to fit its 16 slots.
func publishBurstPair(camera *playbackRTSPCamera, units []media.AccessUnit, gop, pairs, position int) error {
	index := position / pairs
	if pairs > 1 && position == gop*pairs {
		if err := injectOversizedBurst(camera, units, gop); err != nil {
			return err
		}
	}
	frame := playbackRTSPFrame{audioTimestamp: uint32(position * 320)}
	if position%pairs == 0 {
		frame.nalus, frame.videoTimestamp = units[index].NALUs, uint32(units[index].PTS90k)
	}
	return camera.publishFrame(frame)
}

func paceBurst(ctx context.Context, camera *playbackRTSPCamera, units []media.AccessUnit, gop, pairs int, start time.Time, maxLag *time.Duration) error {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for position := 0; position < len(units)*pairs; position++ {
		if position > 0 {
			timer.Reset(time.Until(start.Add(time.Duration(position) * playbackStep)))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		*maxLag = max(*maxLag, time.Since(start)-time.Duration(position)*playbackStep)
		if err := publishBurstPair(camera, units, gop, pairs, position); err != nil {
			return err
		}
	}
	return nil
}

type burstCapture struct {
	pts   []uint32
	split int
	err   error
}

func (p *burstPeer) firstRecord() error {
	if err := p.conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	_, err := p.reader.Peek(2)
	return err
}

// Read independently after the intentional stall. Only timestamps cross the
// worker boundary. The peer retains its PS buffer for byte and pixel checks.
func (p *burstPeer) captureRecovery(ctx context.Context, release <-chan struct{}, gop, pairs int) burstCapture {
	var capture burstCapture
	read := func(video bool) bool {
		pts, err := p.readUnit(video)
		if err != nil {
			capture.err = err
			return false
		}
		capture.pts = append(capture.pts, pts)
		return true
	}
	if pairs == 1 {
		if err := p.firstRecord(); err != nil {
			return burstCapture{err: err}
		}
		select {
		case <-ctx.Done():
			return burstCapture{err: ctx.Err()}
		case <-release:
		}
		if !read(true) {
			return capture
		}
	}
	capture.split = len(p.ps)
	for range gop {
		if !read(true) {
			break
		}
		for range 2 * pairs {
			if !read(false) {
				return capture
			}
		}
	}
	return capture
}

func runBurstReceivers(t *testing.T, camera *playbackRTSPCamera, fast, slow *burstPeer, units []media.AccessUnit, gop, pairs int, live bool) int {
	t.Helper()
	start := time.Now()
	burst := pairs == 1
	var publisher chan error
	var maxLag time.Duration
	var recovery chan burstCapture
	var wantPTS []uint32
	var release chan struct{}
	ctx, cancel := context.WithCancel(t.Context())
	defer func() {
		cancel()
		// A receiver assertion can fail before either worker returns.
		// Unblock the socket, join both workers, and retain the cause of
		// a camera failure even if the first symptom was a read timeout.
		if recovery != nil {
			slow.conn.Close()
			<-recovery
		}
		if publisher != nil {
			if err := <-publisher; err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("camera: %v", err)
			}
		}
	}()
	startRecovery := func() {
		recovery = make(chan burstCapture, 1)
		go func() { recovery <- slow.captureRecovery(ctx, release, gop, pairs) }()
	}
	if live {
		if burst {
			release = make(chan struct{})
			startRecovery()
		}
		publisher = make(chan error, 1)
		go func() { publisher <- paceBurst(ctx, camera, units, gop, pairs, start, &maxLag) }()
	}
	var videoBase, audioBase uint32
	var firstIDRBytes, fastSplit, slowSplit int
	for index, unit := range units {
		if index == gop {
			fastSplit = len(fast.ps)
			if live && !burst {
				// A delayed ACK waits eight seconds for the next IDR. Start
				// its read deadline only once that GOP is due.
				startRecovery()
			} else if !live {
				slowSplit = len(slow.ps)
			}
		}
		for pair := range pairs {
			position := index*pairs + pair
			if !live {
				if err := publishBurstPair(camera, units, gop, pairs, position); err != nil {
					t.Fatal(err)
				}
			}
			if pair == 0 {
				pts := fast.receive(t, true)
				if index == 0 {
					videoBase = pts
					firstIDRBytes = len(fast.ps)
					if burst {
						if live {
							wantPTS = append(wantPTS, pts)
						} else if err := slow.firstRecord(); err != nil {
							t.Fatal(err)
						}
					} else {
						// Miss the IDR while the INVITE awaits ACK.
						slow.ack(t)
					}
				}
				if pts-videoBase != uint32(unit.PTS90k-units[0].PTS90k) {
					t.Fatalf("frame %d: video PTS delta %d, want %d", index, pts-videoBase, unit.PTS90k-units[0].PTS90k)
				}
				if index >= gop {
					if live {
						wantPTS = append(wantPTS, pts)
					} else if slow.receive(t, true) != pts {
						t.Fatalf("second receiver video diverged at frame %d", index)
					}
				}
			}
			for j := range 2 {
				pts := fast.receive(t, false)
				if position == 0 && j == 0 {
					audioBase = pts
				}
				if pts-audioBase != uint32((2*position+j)*1800) || !live && index >= gop && slow.receive(t, false) != pts {
					t.Fatalf("G.711 discontinuity at packet %d", 2*position+j)
				}
				if live && index >= gop {
					wantPTS = append(wantPTS, pts)
				}
			}
		}
		if burst && index == 9 {
			sampleTCPPlayback(t, "blocked")
			if live {
				close(release)
			} else if slow.receive(t, true) != videoBase || !bytes.Equal(fast.ps[:firstIDRBytes], slow.ps) {
				t.Fatal("blocked TCP peer did not receive the entire initial IDR")
			}
		}
		if !live && !burst && index < gop {
			// Before the first IDR the second socket has no RTP to pace
			// the accelerated camera. Wait for that subscriber to consume
			// each 11-unit group instead of racing 440 units into 16 slots.
			deadline := time.Now().Add(time.Second)
			for slow.manager.Snapshot().Sources[0].Targets[1].QueuedFrames != 0 {
				if time.Now().After(deadline) {
					t.Fatal("pending IDR receiver stopped consuming predictive frames")
				}
				time.Sleep(time.Millisecond)
			}
		}
	}
	if live {
		err := <-publisher
		publisher = nil
		t.Logf("camera: %d media steps, max dispatch lag=%v", len(units)*pairs, maxLag)
		if err != nil {
			t.Fatal(err)
		}
		capture := <-recovery
		recovery = nil
		if capture.err != nil {
			t.Fatal(capture.err)
		}
		slowSplit = capture.split
		if !slices.Equal(capture.pts, wantPTS) {
			t.Fatal("independent receiver video or audio timestamps diverged")
		}
		if burst && !bytes.Equal(fast.ps[:firstIDRBytes], slow.ps[:slowSplit]) {
			t.Fatal("blocked TCP peer did not receive the entire initial IDR")
		}
	}
	if !bytes.Equal(fast.ps[fastSplit:], slow.ps[slowSplit:]) {
		t.Fatal("PS bytes diverged after the second IDR")
	}
	avTicks := int64(int32(audioBase - videoBase))
	if avTicks < -9000 || avTicks > 9000 {
		t.Fatalf("unexpected G.711 offset %d ticks relative to presentation order", avTicks)
	}
	if live && fast.maxGap > time.Second {
		t.Fatalf("unblocked peer stalled for %v", fast.maxGap)
	}
	t.Logf("fast first/gap=%v/%v, second first/gap=%v/%v, G.711 vs display=%d ticks",
		fast.first.Sub(start), fast.maxGap, slow.first.Sub(start), slow.maxGap, avTicks)
	return slowSplit
}

func checkBurstPlayback(t *testing.T, row status.Playback, fastID string, gop, pairs int, burst bool) {
	t.Helper()
	video, audio := gop, 2*pairs*gop
	blocked := burst && row.Target != fastID
	if row.Target == fastID {
		video, audio = video*2, audio*2
	} else if blocked {
		video++
	}
	if row.Stage != "closed" || row.Reason != "bye" || row.VideoFrames != uint64(video) || row.AudioPackets != uint64(audio) ||
		row.ReorderedPTS == 0 || row.DTSRegressions != 0 || row.Queue.QueuedFrames != 0 || row.TCPFailure != nil {
		t.Fatalf("unexpected playback after BYE: %+v", row)
	}
	if blocked && (row.Queue.DroppedVideo == 0 || row.Queue.RecoveryEvents == 0) || !blocked && row.Queue.DroppedFrames != 0 {
		t.Fatalf("blocked receiver not isolated: %s %+v", row.Target, row.Queue)
	}
	t.Logf("%s: video=%d audio=%d PTS reorders=%d write max=%d ms queue peak=%d frames/%d bytes dropped=%d video=%d", row.Target,
		row.VideoFrames, row.AudioPackets, row.ReorderedPTS, row.MaxTCPWriteMS, row.Queue.PeakFrames, row.Queue.PeakBytes, row.Queue.DroppedFrames, row.Queue.DroppedVideo)
}
