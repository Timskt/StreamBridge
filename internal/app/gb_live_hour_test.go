//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"
	"github.com/pion/rtp"
)

type gbLiveSoak struct {
	welcome, noticeAt, notice, insertAt, outro, grant int
}

func TestGBLiveAppearanceHour(t *testing.T) {
	var soak gbLiveSoak
	switch os.Getenv("STREAMBRIDGE_TEST_LIVE_HOUR") {
	case "1":
		soak = gbLiveSoak{welcome: 10, noticeAt: 3590, notice: 10, insertAt: 3600, outro: 15, grant: 60}
	case "short":
		soak = gbLiveSoak{welcome: 2, noticeAt: 4, notice: 3, insertAt: 7, outro: 2, grant: 9}
	default:
		t.Skip("set STREAMBRIDGE_TEST_LIVE_HOUR=1 for an unaccelerated hour, or short for a harness check")
	}
	runGBVideoScene(t, gbVideoScene{width: 320, height: 180, playback: "once", audio: "camera", liveSequence: true, liveSoak: &soak})
}

func (s *gbLiveSoak) timeout() time.Duration {
	return time.Duration(s.insertAt+s.outro+50) * time.Second
}

func (s *gbLiveSoak) minimumRenewals() int {
	return max(1, s.insertAt*3/(s.grant*2)-1)
}

func (s *gbLiveSoak) logResources(t *testing.T, gateway *Gateway, branch *variant, stage string) {
	t.Helper()
	resources, child := gateway.ResourceStatus(), branch.processingStatus()
	var processCPU, childCPU float64
	if resources.CPUPercent != nil {
		processCPU = *resources.CPUPercent
	}
	if child.CPUPercent != nil {
		childCPU = *child.CPUPercent
	}
	q := child.InputQueue
	t.Logf("%s: test process (includes fake peers) %.2f%% CPU, RSS %.2f MiB, live heap %.2f MiB, %d FDs (%d sockets), %d goroutines; encoder PID %d / %d starts, %.2f%% CPU, RSS %.2f MiB, queue %d current / %d peak, %d dropped / %d overflow / %d expired",
		stage, processCPU, resources.RSSMiB, resources.LiveHeapMiB, resources.OpenFDs, resources.OpenSockets, resources.Goroutines,
		child.PID, child.Starts, childCPU, child.RSSMiB, q.QueuedFrames, q.PeakFrames, q.DroppedFrames, q.Overflows, q.ExpiredFrames)
}

type gbSoakRegistrar struct {
	responses  chan sip.Message
	registered chan struct{}
	done       chan struct{}
	// The reader alone updates these fields until done is closed.
	err       error
	renewals  int
	keepalive int
}

func startGBSoakRegistrar(t *testing.T, platform *net.UDPConn, sipAddr *net.UDPAddr, device string, grant int) *gbSoakRegistrar {
	t.Helper()
	r := &gbSoakRegistrar{responses: make(chan sip.Message, 8), registered: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.err = r.serve(platform, sipAddr, device, grant)
	}()
	t.Cleanup(func() {
		platform.Close()
		<-r.done
	})
	select {
	case <-r.registered:
		return r
	case <-r.done:
		t.Fatalf("registrar stopped before the first REGISTER: %v", r.err)
	case <-time.After(3 * time.Second):
		t.Fatal("the camera did not register")
	}
	return nil
}

func (r *gbSoakRegistrar) response(t *testing.T) sip.Message {
	t.Helper()
	select {
	case response := <-r.responses:
		return response
	case <-r.done:
		t.Fatalf("registrar stopped while waiting for a SIP response: %v", r.err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a SIP response")
	}
	return nil
}

func (r *gbSoakRegistrar) finish(t *testing.T, minimumRenewals int) {
	t.Helper()
	select {
	case <-r.done:
		if r.err != nil || r.renewals < minimumRenewals || r.keepalive < max(1, r.renewals) {
			t.Fatalf("registrar: %d renewals (want >=%d), %d keepalives, stop result %v", r.renewals, minimumRenewals, r.keepalive, r.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for REGISTER Expires: 0")
	}
	t.Logf("one registration binding, %d in-time renewals, %d acknowledged Keepalives, explicit unregister", r.renewals, r.keepalive)
}

func (r *gbSoakRegistrar) serve(platform *net.UDPConn, sipAddr *net.UDPAddr, device string, grant int) error {
	var wire [8192]byte
	expected := sipAddr.AddrPort()
	var callID, binding string
	var registerSeq uint32
	var expiresAt time.Time
	for {
		n, peer, err := platform.ReadFromUDPAddrPort(wire[:])
		if err != nil {
			return err
		}
		if peer.Port() != expected.Port() || peer.Addr().Unmap() != expected.Addr().Unmap() {
			return fmt.Errorf("unexpected SIP socket")
		}
		msg, err := sip.ParseMessage(wire[:n])
		if err != nil {
			return fmt.Errorf("parse loopback SIP: %w", err)
		}
		request, ok := msg.(*sip.Request)
		if !ok {
			select {
			case r.responses <- msg:
			default:
				return fmt.Errorf("unexpected surplus dialog responses")
			}
			continue
		}
		from := request.From()
		if from == nil || from.Address.User != device || from.Address.Host != "test" {
			return fmt.Errorf("gateway request used an unexpected AOR")
		}
		response := sip.NewResponseFromRequest(request, 200, "OK", nil)
		var first, closing bool
		switch request.Method {
		case sip.REGISTER:
			to, contact, id, seq := request.To(), request.Contact(), request.CallID(), request.CSeq()
			lifetime := request.GetHeader("Expires")
			if to == nil || to.Address.User != device || to.Address.Host != "test" || contact == nil || contact.Address.User != device || id == nil || seq == nil || lifetime == nil {
				return fmt.Errorf("REGISTER lacked the expected identities and headers")
			}
			requested, err := strconv.Atoi(lifetime.Value())
			if err != nil {
				return fmt.Errorf("invalid REGISTER lifetime")
			}
			first, closing = callID == "", requested == 0
			if first {
				if requested != 120 || seq.SeqNo == 0 || id.Value() == "" {
					return fmt.Errorf("invalid initial registration")
				}
				callID, binding = id.Value(), contact.Address.String()
			} else if id.Value() != callID || contact.Address.String() != binding || seq.SeqNo != registerSeq+1 || !time.Now().Before(expiresAt) || (!closing && requested != grant) {
				return fmt.Errorf("REGISTER changed its binding or sequence, missed renewal, or ignored the Contact lifetime")
			}
			registerSeq = seq.SeqNo
			if !closing {
				// Give two different values to exercise Contact's precedence.
				response.AppendHeader(sip.NewHeader("Expires", "120"))
				response.AppendHeader(sip.NewHeader("Contact", fmt.Sprintf("<%s>;expires=%d", binding, grant)))
				expiresAt = time.Now().Add(time.Duration(grant) * time.Second)
				if !first {
					r.renewals++
				}
			} else {
				response.AppendHeader(sip.NewHeader("Expires", "0"))
			}
		case sip.MESSAGE:
			var notify struct {
				XMLName  xml.Name `xml:"Notify"`
				CmdType  string
				DeviceID string
				Status   string
			}
			if callID == "" || !time.Now().Before(expiresAt) || xml.Unmarshal(request.Body(), &notify) != nil ||
				notify.CmdType != "Keepalive" || notify.DeviceID != device || notify.Status != "OK" {
				return fmt.Errorf("invalid Keepalive for the live registration")
			}
			r.keepalive++
		default:
			return fmt.Errorf("unexpected gateway request %s", request.Method)
		}
		if _, err := platform.WriteToUDPAddrPort([]byte(response.String()), peer); err != nil {
			return err
		}
		if first {
			close(r.registered)
		}
		if closing {
			return nil
		}
	}
}

func (s *gbLiveSoak) collect(t *testing.T, ctx context.Context, ffmpeg string, gateway *Gateway, branch *variant,
	receiver *net.TCPConn, readRTP func(int) rtp.Packet, registrar *gbSoakRegistrar, cameraAudio byte, clipFrames int) {
	t.Helper()
	decodeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	decoder := exec.CommandContext(decodeCtx, ffmpeg, "-v", "error", "-xerror", "-threads", "1", "-f", "mpeg",
		"-probesize", "32768", "-analyzeduration", "500000", "-i", "pipe:0", "-map", "0:v:0", "-an",
		"-vsync", "0", "-threads", "1", "-pix_fmt", "yuv420p", "-f", "rawvideo", "pipe:1")
	var errLog bytes.Buffer
	decoder.Stderr = &errLog
	input, err := decoder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output, err := decoder.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	if err := decoder.Start(); err != nil {
		t.Fatal(err)
	}
	stamps := make(chan time.Time, 256)
	restored, decoderDone := make(chan struct{}), make(chan struct{})
	var pictures gbSoakPictures
	var decodeErr error
	go func() {
		defer close(decoderDone)
		decodeErr = pictures.read(output, stamps, restored, clipFrames)
		if decodeErr != nil {
			cancel()
		}
		if waitErr := decoder.Wait(); waitErr != nil && decodeErr == nil {
			decodeErr = fmt.Errorf("continuous FFmpeg decoding: %w", waitErr)
		}
	}()
	defer func() {
		close(stamps)
		cancel()
		<-decoderDone
		if decodeErr != nil && t.Failed() {
			t.Logf("decoder ended after %d pictures: %v, stderr %q", pictures.frames, decodeErr, bytes.TrimSpace(errLog.Bytes()))
		}
	}()

	var timing gbSoakTiming
	var first, sampled time.Time
	for n := 0; ; n++ {
		select {
		case <-decoderDone:
			t.Fatalf("decoder stopped before the end of the programme: %v, stderr %q", decodeErr, bytes.TrimSpace(errLog.Bytes()))
		case <-registrar.done:
			t.Fatalf("registration did not stay online: %v", registrar.err)
		default:
		}
		if err := receiver.SetReadDeadline(time.Now().Add(4 * time.Second)); err != nil {
			t.Fatal(err)
		}
		packet, now := readRTP(n), time.Now()
		if packet.Marker {
			if first.IsZero() {
				first = now
			}
			if err := timing.video(packet.Timestamp, now); err != nil {
				t.Fatal(err)
			}
			select {
			case stamps <- now:
			default:
				t.Fatal("decoder fell more than 256 video frames behind the live receiver")
			}
		} else if audio := readGBSceneAudio(t, packet.Payload, packet.Timestamp); audio != nil {
			if bytes.Count(audio, []byte{cameraAudio}) != len(audio) {
				t.Fatal("G.711 A-law payload changed during the programme")
			}
			if err := timing.audio(packet.Timestamp); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := input.Write(packet.Payload); err != nil {
			t.Fatalf("write PS to the continuing decoder: %v", err)
		}
		if !packet.Marker {
			continue
		}
		if sampled.IsZero() || now.Sub(sampled) >= time.Minute {
			sampled = now
			s.logResources(t, gateway, branch, now.Sub(first).Round(time.Second).String())
		}
		select {
		case <-restored:
			goto finish
		default:
			if now.Sub(first) > time.Duration(s.insertAt+s.outro+26)*time.Second {
				t.Fatalf("after %s the programme has not restored the camera after the final overlay", now.Sub(first))
			}
		}
	}

finish:
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	<-decoderDone
	if decodeErr != nil {
		t.Fatalf("decode live programme: %v, stderr %q", decodeErr, bytes.TrimSpace(errLog.Bytes()))
	}
	if err := pictures.verify(s, clipFrames); err != nil {
		t.Fatal(err)
	}
	if pictures.frames != timing.videoFrames || len(stamps) != 0 || timing.audioPackets < timing.videoFrames ||
		timing.maxArrival > 1500*time.Millisecond || timing.maxVideoPTS > 1250*time.Millisecond || timing.maxAudioPTS > 1250*time.Millisecond || timing.maxSkew > 120*time.Millisecond {
		t.Fatalf("continuous PS: %d decoded/%d video markers, %d audio packets, %d timestamps unused; max arrival %s, PTS gap video %s/audio %s, A/V %s",
			pictures.frames, timing.videoFrames, timing.audioPackets, len(stamps), timing.maxArrival, timing.maxVideoPTS, timing.maxAudioPTS, timing.maxSkew)
	}
	for i, phase := range [...]string{"camera", "welcome", "notice", "insertion", "outro", "restored"} {
		t.Logf("%s: %d decoded frames, first %s, last %s from the first delivered picture", phase, pictures.seen[i], pictures.first[i], pictures.last[i])
	}
	t.Logf("continuous PS: %d decoded frames, %d G.711 A-law packets, longest video arrival interval %s, longest video/audio PTS intervals %s/%s, largest nearest A/V distance %s",
		pictures.frames, timing.audioPackets, timing.maxArrival, timing.maxVideoPTS, timing.maxAudioPTS, timing.maxSkew)
	s.logResources(t, gateway, branch, "camera restored")
}

const (
	gbSoakCamera = iota
	gbSoakWelcome
	gbSoakNotice
	gbSoakInsert
	gbSoakOutro
	gbSoakRestored
	gbSoakPhases
)

type gbSoakPictures struct {
	frames, previousPhase, lastAppearance, restoredChanges int
	start                                                  time.Time
	seen                                                   [gbSoakPhases]int
	first, last                                            [gbSoakPhases]time.Duration
	previous                                               byte
}

func (p *gbSoakPictures) read(output io.Reader, stamps <-chan time.Time, restored chan<- struct{}, clipFrames int) error {
	const width, height = 320, 180
	var frame [width * height * 3 / 2]byte
	for {
		_, err := io.ReadFull(output, frame[:])
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read raw picture %d: %w", p.frames, err)
		}
		// The receiver queues the stamp before supplying the final RTP fragment.
		var stamp time.Time
		select {
		case stamp = <-stamps:
		default:
		}
		if stamp.IsZero() {
			return fmt.Errorf("decoder produced an extra picture at index %d", p.frames)
		}
		if p.start.IsZero() {
			p.start = stamp
		}
		if frame[8*width+8] > 24 {
			return fmt.Errorf("decoded picture %d lost the privacy mask", p.frames)
		}
		luma := frame[90*width+160]
		phase := gbSoakCamera
		switch {
		case luma >= 130:
			phase = gbSoakInsert
			index := p.seen[phase]
			if want := 155 + 2*index; index >= clipFrames || int(luma) < want-4 || int(luma) > want+4 {
				return fmt.Errorf("insertion picture %d decoded with Y=%d, want %d", index, luma, want)
			}
		case frame[48*width+48] > 200:
			phase = gbSoakWelcome
		case frame[48*width+112] > 200:
			phase = gbSoakNotice
		case frame[48*width+240] > 200:
			phase = gbSoakOutro
		case p.lastAppearance >= gbSoakOutro:
			phase = gbSoakRestored
			if luma != p.previous {
				p.restoredChanges++
			}
		}
		if phase != gbSoakCamera {
			if phase < p.lastAppearance || phase > p.lastAppearance+1 || (p.seen[phase] != 0 && phase != p.previousPhase) {
				return fmt.Errorf("phase %d at picture %d after phase %d, counts %v", phase, p.frames, p.lastAppearance, p.seen)
			}
			p.lastAppearance = phase
		}
		if phase != gbSoakInsert && (luma < 38 || luma > 119) {
			return fmt.Errorf("picture %d in phase %d is neither the camera nor the inset marker: Y=%d", p.frames, phase, luma)
		}
		if p.seen[phase] == 0 {
			p.first[phase] = stamp.Sub(p.start)
		}
		p.last[phase] = stamp.Sub(p.start)
		p.seen[phase]++
		p.frames++
		p.previousPhase, p.previous = phase, luma
		if phase == gbSoakRestored && p.seen[phase] == 36 {
			close(restored)
		}
	}
}

func (p *gbSoakPictures) verify(s *gbLiveSoak, clipFrames int) error {
	if p.seen[gbSoakWelcome] < 10 || p.seen[gbSoakNotice] < 10 || p.seen[gbSoakInsert] != clipFrames ||
		p.seen[gbSoakOutro] < 10 || p.seen[gbSoakRestored] < 36 || p.restoredChanges < 20 {
		return fmt.Errorf("incomplete programme: counts %v, first times %v, restored changes %d", p.seen, p.first, p.restoredChanges)
	}
	for phase, seconds := range map[int]int{gbSoakNotice: s.noticeAt, gbSoakInsert: s.insertAt} {
		want := time.Duration(seconds) * time.Second
		if at := p.first[phase]; at < want-100*time.Millisecond || at > want+12*time.Second {
			return fmt.Errorf("phase %d first received at %s, scheduled after %s of successful video delivery", phase, at, want)
		}
	}
	if p.first[gbSoakOutro]-p.first[gbSoakInsert] < time.Duration(clipFrames-1)*40*time.Millisecond {
		return fmt.Errorf("final overlay preceded the clip's end: times %v", p.first)
	}
	return nil
}

// Audio usually trails the matching video by a few packets. Keep a short
// window in both directions so the whole hour can be compared in constant RAM.
type gbSoakTiming struct {
	videoFrames, audioPackets                     int
	videoPTS, audioPTS                            uint32
	arrival                                       time.Time
	maxArrival, maxVideoPTS, maxAudioPTS, maxSkew time.Duration
	pending                                       [64]uint32
	waiting                                       int
	recentAudio                                   [128]uint32
}

func (s *gbSoakTiming) video(pts uint32, now time.Time) error {
	if s.videoFrames > 0 {
		step := int32(pts - s.videoPTS)
		if step <= 0 {
			return fmt.Errorf("video RTP time regressed at frame %d by %d ticks", s.videoFrames, step)
		}
		s.maxArrival = max(s.maxArrival, now.Sub(s.arrival))
		s.maxVideoPTS = max(s.maxVideoPTS, gbSceneDuration(step))
		if s.audioPackets == 0 || int32(s.audioPTS-pts) < 0 {
			if s.waiting == len(s.pending) {
				return fmt.Errorf("more than %d video frames arrived without matching audio", len(s.pending))
			}
			s.pending[s.waiting] = pts
			s.waiting++
		} else {
			distance := int32(s.audioPTS - pts)
			for i := 2; i <= min(s.audioPackets, len(s.recentAudio)); i++ {
				older := int32(s.recentAudio[(s.audioPackets-i)%len(s.recentAudio)] - pts)
				distance = min(distance, gbSceneAbs(older))
				if older <= 0 {
					break
				}
			}
			s.maxSkew = max(s.maxSkew, gbSceneDuration(distance))
		}
	}
	s.videoFrames++
	s.videoPTS, s.arrival = pts, now
	return nil
}

func (s *gbSoakTiming) audio(pts uint32) error {
	if s.audioPackets > 0 {
		step := int32(pts - s.audioPTS)
		if step <= 0 {
			return fmt.Errorf("G.711 RTP time regressed at packet %d by %d ticks", s.audioPackets, step)
		}
		s.maxAudioPTS = max(s.maxAudioPTS, gbSceneDuration(step))
	}
	var matched int
	for matched < s.waiting && int32(pts-s.pending[matched]) >= 0 {
		distance := int32(pts - s.pending[matched])
		if s.audioPackets > 0 {
			distance = min(distance, gbSceneAbs(int32(s.audioPTS-s.pending[matched])))
		}
		s.maxSkew = max(s.maxSkew, gbSceneDuration(distance))
		matched++
	}
	s.waiting -= matched
	copy(s.pending[:s.waiting], s.pending[matched:matched+s.waiting])
	s.recentAudio[s.audioPackets%len(s.recentAudio)] = pts
	s.audioPackets++
	s.audioPTS = pts
	return nil
}
