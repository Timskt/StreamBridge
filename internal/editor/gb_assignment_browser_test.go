//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/yapingcat/gomedia/go-codec"
	"github.com/yapingcat/gomedia/go-mpeg2"

	"streambridge/internal/config"
	"streambridge/internal/status"
)

// Both calls remain active while Chromium changes one binding at a time.
// The unselected destination acts as a continuous control for every edit.
func TestGBAssignmentBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_GB_ASSIGNMENT_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_GB_ASSIGNMENT_BROWSER=1 for live Chromium and two GB receivers")
	}
	for _, limit := range []int{2, 3} {
		t.Run("max_sessions_"+strconv.Itoa(limit), func(t *testing.T) {
			testGBAssignment(t, limit)
		})
	}
}

func testGBAssignment(t *testing.T, limit int) {
	t.Helper()
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", ff)
	url, camera := topologyCamera(t)
	web := testEditor(t)
	reserve := workflowGBSocket(t)
	peer := topologyRegistrar{t, workflowGBSocket(t), reserve.LocalAddr().(*net.UDPAddr)}
	if err := reserve.Close(); err != nil {
		t.Fatal(err)
	}
	left := config.Platform{ID: "left", DeviceID: "parent-id", ChannelID: "primary-channel", Server: peer.conn.LocalAddr().String(),
		ServerID: "registrar", Domain: "example", Username: "local-user", Password: randomLocalID(t), RegisterExpires: 120, KeepaliveSeconds: 120}
	right := left
	right.ID, right.DeviceID, right.ChannelID = "right", "door-id", "own-channel"
	cfg := config.Config{
		SIP:      config.SIPConfig{ListenAddress: peer.address.String(), AdvertisedIP: "127.0.0.1", RTPListenIP: "127.0.0.1"},
		LogLevel: "error", FilterMaxWorkers: 1,
		Filters: []config.Filter{
			{ID: "privacy", GOP: 5, BitrateKbps: 480, Layers: []config.FilterLayer{{Type: "mask", Width: 96, Height: 80}}},
			{ID: "other", Layers: []config.FilterLayer{{Type: "hflip"}}},
		},
		// At two slots the last filtered reader must reclaim its encoder's
		// AU slot on release. Three slots allow the queues to overlap.
		Sources: []config.Source{{ID: "cam", URL: url, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1,
			QueueSize: 8, QueueMaxKiB: 512, QueueMaxMS: 500, MaxSessions: limit, Targets: []config.Platform{left, right}}},
	}
	ctx, cancel := context.WithCancel(t.Context())
	gateway, done := startAssetBrowserGateway(t, ctx, web, cfg)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("gateway did not stop")
		}
	}()
	peer.registrations(false)
	stopLeft := peer.invite(left.DeviceID, left.ChannelID, 100000031)
	stopRight := peer.invite(right.DeviceID, right.ChannelID, 100000032)
	samples := runAssignmentBrowser(t, web)
	// The original dialog tags must still work after four reloads.
	captures := []topologyCapture{stopLeft(), stopRight()}
	if camera.plays.Load() != 1 {
		t.Fatalf("expected one camera PLAY, got %d", camera.plays.Load())
	}
	if err := camera.waitForNoSessions(12 * time.Second); err != nil {
		t.Fatal(err)
	}
	waitAssetLive(t, "encoder, sessions or queues not released", 5*time.Second, func() bool {
		limit := gateway.FilterLimitStatus()
		processes := gateway.ProcessingStatus()
		snapshot := gateway.Monitor.Current()
		if limit.Active != 0 || limit.Waiting != 0 || len(processes) != 1 || processes[0].Starts != 1 || processes[0].PID != 0 || processes[0].State != "idle" ||
			len(snapshot.Sources) != 1 || len(snapshot.Playbacks) != 2 || snapshot.MediaWindow == nil || len(snapshot.MediaWindow.Playbacks) != 0 {
			return false
		}
		s := snapshot.Sources[0]
		return s.Sessions == 0 && s.AUQueue.QueuedFrames == 0 && s.PSQueue.QueuedFrames == 0 && processes[0].InputQueue.QueuedFrames == 0
	})
	closed := gateway.Monitor.Current().Playbacks
	cancel()
	peer.registrations(true)
	shared := make(map[uint32][]byte)
	for index, capture := range captures {
		first := samples[0].Calls[index]
		var terminal status.Playback
		for _, call := range closed {
			if call.ID == first.ID {
				terminal = call
			}
		}
		if terminal.Stage != "closed" || terminal.FirstVideoMS == nil || terminal.ACKMS == nil || terminal.MediaEpoch != 2 ||
			terminal.DTSRegressions != 0 || terminal.ReorderedPTS != 0 || terminal.VideoFrames != uint64(len(capture.frames)) {
			t.Fatalf("%s terminal stage %q, epoch %d, DTS regressions %d, PTS reversals %d, written/received %d/%d", first.Target, terminal.Stage, terminal.MediaEpoch, terminal.DTSRegressions, terminal.ReorderedPTS, terminal.VideoFrames, len(capture.frames))
		}
		capture.check(t, terminal)
		t.Logf("%s: first write %d ms, longest write interval %d ms, queue peak %d, keyframe recoveries %d", first.Target, *terminal.FirstVideoMS, terminal.MaxVideoGapMS, terminal.QueuePeakFrames, terminal.Recoveries)
		verifyAssignmentCapture(t, index, capture, samples, shared)
	}
}

type assignmentSample struct {
	Calls []status.Playback
	RSS   float64
	CPU   *float64
}

func runAssignmentBrowser(t *testing.T, web *Server) []assignmentSample {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", filepath.Join("..", "..", "scripts", "gb-assignment-live-smoke.cjs"))
	cmd.Env = append(browserProcessEnv(), "STREAMBRIDGE_LIVE_URL="+web.Address(), "STREAMBRIDGE_LIVE_CODE="+web.code,
		"STREAMBRIDGE_TEST_BROWSER="+firstNonEmpty(os.Getenv("STREAMBRIDGE_TEST_BROWSER"), os.Getenv("BROWSER")))
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("assignment browser: %v (%s)", err, strings.ReplaceAll(stderr.String(), web.code, "[redacted]"))
	}
	var samples []assignmentSample
	if json.Unmarshal(raw, &samples) != nil || len(samples) != 5 {
		t.Fatal("expected all five live phases from Chromium")
	}
	for phase, s := range samples {
		if len(s.Calls) != 2 || s.Calls[0].ID == s.Calls[1].ID {
			t.Fatalf("phase %d: missing or duplicated dialogs", phase)
		}
		for i, call := range s.Calls {
			initial := samples[0].Calls[i]
			if initial.ID != call.ID || initial.StartedUnixMS != call.StartedUnixMS || call.Target != []string{"left", "right"}[i] ||
				phase > 0 && call.VideoFrames <= samples[phase-1].Calls[i].VideoFrames {
				t.Fatalf("phase %d: dialog %d changed or stopped", phase, i)
			}
		}
	}
	t.Logf("two calls on the same encoder: RSS %.2f MiB", samples[2].RSS)
	if cpu := samples[2].CPU; cpu != nil {
		t.Logf("encoder CPU %.1f%% of one core", *cpu)
	}
	return samples
}

// Decode the original continuous PS rather than separate clips per phase. An
// inter frame from a retired rendition must not be accepted during handoff.
func verifyAssignmentCapture(t *testing.T, index int, capture topologyCapture, samples []assignmentSample, shared map[uint32][]byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-xerror", "-threads", "1", "-f", "mpeg", "-i", "pipe:0", "-an", "-filter_threads", "1", "-vsync", "0", "-pix_fmt", "gray", "-threads", "1", "-f", "rawvideo", "pipe:1")
	cmd.Stdin = bytes.NewReader(capture.ps)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()
	pixels := make([]byte, 320*180)
	var previous [sha256.Size]byte
	var steadyGap, switchGap time.Duration
	var state, common, offset int
	var counts [3]int
	masked := make([]bool, len(capture.frames))
	for i, frame := range capture.frames {
		if _, err := io.ReadFull(out, pixels); err != nil {
			t.Fatalf("receiver %d frame %d decode: %v", index, i, err)
		}
		signature := sha256.Sum256(pixels)
		if previous == signature {
			t.Fatalf("receiver %d: frozen pixels at frame %d", index, i)
		}
		previous = signature
		// Exclude the lossy boundary of the 96x80 black mask. The moving
		// reference video is bright throughout this area on the raw path.
		var peak byte
		for y := 8; y < 72; y++ {
			for _, p := range pixels[y*320+8 : y*320+88] {
				peak = max(peak, p)
			}
		}
		masked[i] = peak < 32
		transition := i > 0 && masked[i] != masked[i-1]
		if transition {
			state++
		}
		if state >= len(counts) || masked[i] != (state == 1) {
			t.Fatalf("receiver %d frame %d: unexpected protected/raw transition", index, i)
		}
		counts[state]++
		payload := capture.ps[offset:frame.end]
		offset = frame.end
		checkAssignmentClocks(t, payload, frame.pts, i == 0 || transition)
		if i > 0 {
			prior := capture.frames[i-1]
			step, gap := frame.pts-prior.pts, frame.at.Sub(prior.at)
			if step == 0 || step > 225000 || !transition && step != 9000 {
				t.Fatalf("receiver %d frame %d: RTP step %d (switch=%t)", index, i, step, transition)
			}
			if transition {
				switchGap = max(switchGap, gap)
			} else {
				steadyGap = max(steadyGap, gap)
			}
		}
		if !masked[i] {
			continue
		}
		if index == 0 {
			shared[frame.pts] = payload
		} else if expected, ok := shared[frame.pts]; ok {
			if !bytes.Equal(expected, payload) {
				t.Fatalf("different encoded PS at shared PTS %d", frame.pts)
			}
			common++
		}
	}
	if _, err := out.Read(pixels[:1]); err != io.EOF {
		t.Fatalf("receiver %d has extra decoded data", index)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("receiver %d continuous decode: %v", index, err)
	}
	for phase, s := range samples {
		call := s.Calls[index]
		capture.check(t, call)
		if masked[call.VideoFrames-1] != (phase == index+1 || phase == index+2) {
			t.Fatalf("receiver %d: wrong pixels at phase %d", index, phase)
		}
	}
	t.Logf("receiver %d: decoded %d frames (raw/protected/raw %v), max steady gap %v, switch gap %v", index, len(masked), counts, steadyGap.Round(time.Microsecond), switchGap.Round(time.Microsecond))
	if steadyGap > 600*time.Millisecond || switchGap > 2500*time.Millisecond || min(counts[0], counts[1], counts[2]) < 4 {
		t.Fatal("stalled stream or insufficient frame coverage")
	}
	if index == 1 {
		if common < 4 {
			t.Fatalf("only %d identical protected PS frames at shared timestamps", common)
		}
		t.Logf("%d equal-PTS protected frames byte-identical, one PLAY and one encoder, both calls and queues released", common)
	}
}

func checkAssignmentClocks(t *testing.T, payload []byte, pts uint32, random bool) {
	t.Helper()
	start := bytes.Index(payload, []byte{0, 0, 1, 0xe0})
	var pack mpeg2.PSPackHeader
	var pes mpeg2.PesPacket
	if start < 0 || pack.Decode(codec.NewBitStream(payload)) != nil || pes.Decode(codec.NewBitStream(payload[start:])) != nil {
		t.Fatal("incomplete video PS or PES")
	}
	// The fixture has no B frames. ProgramMuxer adds 40 ms to PTS and DTS.
	if uint32(pack.System_clock_reference_base) != pts || uint32(pes.Pts) != pts+3600 || pes.Dts != pes.Pts {
		t.Fatalf("inconsistent PS clocks: RTP=%d SCR=%d PTS=%d DTS=%d", pts, pack.System_clock_reference_base, pes.Pts, pes.Dts)
	}
	if !random {
		return
	}
	var sps, pps bool
	for _, nalu := range splitAnnexBNALUs(pes.Pes_payload) {
		switch nalu[0] & 31 {
		case 7:
			sps = true
		case 8:
			pps = true
		case 5:
			if sps && pps {
				return
			}
		}
	}
	t.Fatalf("handoff at %d is missing SPS, PPS or IDR", pts)
}
