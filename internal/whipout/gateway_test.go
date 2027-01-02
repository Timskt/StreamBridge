//go:build !lite && !liteweb

package whipout_test

import (
	"bytes"
	"context"
	"io"
	"net"
	"os/exec"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
	"gopkg.in/yaml.v3"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/rtspout"
	"streambridge/internal/whipout"
)

const whipFixtureWidth, whipFixtureHeight = 160, 96

func makeWHIPFixture(t *testing.T, ctx context.Context, ffmpeg, filter string) []media.AccessUnit {
	t.Helper()
	args := []string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10"}
	if filter != "" {
		args = append(args, "-vf", filter)
	}
	args = append(args,
		"-frames:v", "10", "-an", "-c:v", "libx264", "-profile:v", "baseline", "-level:v", "3.1", "-threads", "1", "-preset", "ultrafast",
		"-g", "10", "-bf", "0", "-x264-params", "aud=1:repeat-headers=1:scenecut=0", "-f", "h264", "pipe:1")
	raw, err := exec.CommandContext(ctx, ffmpeg, args...).Output()
	if err != nil {
		t.Fatalf("generate the loopback camera: %v", err)
	}
	var units []media.AccessUnit
	for len(raw) > 4 {
		size := bytes.Index(raw[4:], []byte{0, 0, 0, 1, 9}) + 4
		if size == 3 {
			size = len(raw)
		}
		var unit h264.AnnexB
		if err := unit.Unmarshal(raw[:size]); err != nil || len(unit) < 2 {
			t.Fatalf("bad loopback fixture: %v", err)
		}
		units = append(units, media.AccessUnit{Codec: media.CodecH264, Random: h264.IsRandomAccess(unit), NALUs: unit[1:]})
		raw = raw[size:]
	}
	if len(units) != 10 || !units[0].Random {
		t.Fatalf("unexpected loopback GOP length: %d", len(units))
	}
	return units
}

func decodeWHIPFixture(t *testing.T, ctx context.Context, ffmpeg string, annexB io.Reader, frames int) []byte {
	t.Helper()
	return decodePublishedProgram(t, ctx, ffmpeg, "h264", annexB, frames)
}

func decodePublishedProgram(t *testing.T, ctx context.Context, ffmpeg, format string, annexB io.Reader, frames int) []byte {
	t.Helper()
	command := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-xerror", "-threads", "1", "-f", format, "-i", "pipe:0",
		"-an", "-threads", "1", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
	command.Stdin = annexB
	pixels, err := command.Output()
	if err != nil || len(pixels) != frames*whipFixtureWidth*whipFixtureHeight {
		t.Fatalf("WHIP did not decode %d complete frames: %d bytes, %v", frames, len(pixels), err)
	}
	return pixels
}

func TestGatewayWHIPPausesAndResumesLiveRTP(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 24*time.Second)
	defer cancel()
	units := makeWHIPFixture(t, ctx, ffmpeg, "")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	feed := media.NewFanout(16)
	camera, err := rtspout.Start(ctx, address, []rtspout.Route{{Config: config.RTSPOutput{Path: "/camera", Username: "fixture", Password: "fixture-only"}, Input: feed}})
	if err != nil {
		t.Fatal(err)
	}
	defer camera.Close()
	feedDone := make(chan struct{})
	go func() {
		defer close(feedDone)
		clock := time.NewTicker(100 * time.Millisecond)
		defer clock.Stop()
		for n := int64(0); ; n++ {
			select {
			case <-ctx.Done():
				return
			case now := <-clock.C:
				unit := units[n%int64(len(units))]
				unit.PTS90k, unit.DTS90k, unit.Received = n*9000, n*9000, now
				feed.PublishUnit(unit)
			}
		}
	}()
	defer func() { cancel(); <-feedDone }()

	whipURL, packets, counts := whipout.NewGatewayReceiver(t)
	fixture := config.Config{LogLevel: "error", Sources: []config.Source{{
		ID: "camera", URL: "rtsp://fixture:fixture-only@" + address + "/camera", RTSPTransport: "tcp", OnDemand: true,
		WHIPOutputs: []config.WHIPOutput{{URL: whipURL}},
	}}}
	encode := func() []byte {
		t.Helper()
		data, err := yaml.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	cfg, err := config.Parse(encode())
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ready, finished := make(chan *app.Gateway, 1), make(chan error, 1)
	go func() {
		finished <- app.RunWithOptions(ctx, cfg, "test", app.Options{Serve: func(ctx context.Context, g *app.Gateway) error {
			ready <- g
			<-ctx.Done()
			return nil
		}})
	}()
	defer func() {
		cancel()
		select {
		case err := <-finished:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(5 * time.Second):
			t.Error("gateway did not stop after releasing live WHIP")
		}
	}()
	var gateway *app.Gateway
	select {
	case <-ctx.Done():
		t.Fatal("gateway not ready")
	case err := <-finished:
		finished <- err
		t.Fatalf("gateway exited at startup: %v", err)
	case gateway = <-ready:
	}
	reload := func(paused bool) {
		t.Helper()
		fixture.Sources[0].WHIPOutputs[0].Disabled = paused
		if err := gateway.Reload(encode()); err != nil {
			t.Fatal(err)
		}
	}
	receive := func() {
		t.Helper()
		decoder := &rtph264.Decoder{PacketizationMode: 1}
		if err := decoder.Init(); err != nil {
			t.Fatal(err)
		}
		timer := time.NewTimer(6 * time.Second)
		defer timer.Stop()
		var annexB bytes.Buffer
		var lastTimestamp uint32
		var lastArrival time.Time
		var longestGap time.Duration
		for frame := 0; frame < 4; {
			select {
			case <-timer.C:
				t.Fatalf("WHIP received only %d video access units", frame)
			case packet := <-packets:
				au, err := decoder.Decode(packet)
				if err == rtph264.ErrMorePacketsNeeded || err == rtph264.ErrNonStartingPacketAndNoPrevious {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				if frame == 0 && !h264.IsRandomAccess(au) {
					continue
				}
				arrival := time.Now()
				if frame > 0 {
					if delta := packet.Timestamp - lastTimestamp; delta != 9000 {
						t.Fatalf("WHIP media time is not continuous: delta %d", delta)
					}
					longestGap = max(longestGap, arrival.Sub(lastArrival))
				}
				lastTimestamp = packet.Timestamp
				lastArrival = arrival
				for _, nal := range au {
					annexB.Write([]byte{0, 0, 0, 1})
					annexB.Write(nal)
				}
				frame++
			}
		}
		pixels := decodeWHIPFixture(t, ctx, ffmpeg, &annexB, 4)
		const frameBytes = whipFixtureWidth * whipFixtureHeight
		for n := 1; n < 4; n++ {
			if bytes.Equal(pixels[(n-1)*frameBytes:n*frameBytes], pixels[n*frameBytes:(n+1)*frameBytes]) {
				t.Fatalf("WHIP repeated pixels at frame %d", n)
			}
		}
		if longestGap > time.Second {
			t.Fatalf("WHIP video stalled for %s after its first frame", longestGap)
		}
		t.Logf("WHIP decoded four changing frames with a maximum arrival gap of %s", longestGap.Round(time.Millisecond))
	}
	checkResources := func(posts, deletes int32) {
		t.Helper()
		p, d := counts()
		if p != posts || d != deletes {
			t.Fatalf("unexpected WHIP resource counts: %d POST and %d DELETE", p, d)
		}
	}
	receive()
	reload(true)
	checkResources(1, 1)
	// Allow in-flight RTP from the closed connection to finish arriving.
	drain := time.NewTimer(100 * time.Millisecond)
	for paused := true; paused; {
		select {
		case <-drain.C:
			paused = false
		case <-packets:
		}
	}
	quiet := time.NewTimer(250 * time.Millisecond)
	defer quiet.Stop()
	select {
	case <-quiet.C:
	case <-packets:
		t.Fatal("WHIP receiver still gets RTP after the output paused")
	}
	checkResources(1, 1)
	reload(false)
	receive()
	reload(true)
	checkResources(2, 2)
}

func TestWHIPRebindAndFlushKeepMaskedVideoDecodable(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 24*time.Second)
	defer cancel()
	const brightRegion = "drawbox=x=16:y=16:w=64:h=32:color=white:t=fill"
	original := makeWHIPFixture(t, ctx, ffmpeg, brightRegion)
	masked := makeWHIPFixture(t, ctx, ffmpeg, brightRegion+",drawbox=x=16:y=16:w=32:h=32:color=black:t=fill")
	widerMask := makeWHIPFixture(t, ctx, ffmpeg, brightRegion+",drawbox=x=16:y=16:w=64:h=32:color=black:t=fill")
	url, packets, counts := whipout.NewGatewayReceiver(t)
	first, replacement := media.NewFanout(16), media.NewFanout(16)
	output, err := whipout.Start(ctx, first, url)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	waitFor := func(ready func() bool) {
		t.Helper()
		poll := time.NewTicker(5 * time.Millisecond)
		defer poll.Stop()
		timeout := time.NewTimer(2 * time.Second)
		defer timeout.Stop()
		for !ready() {
			select {
			case <-poll.C:
			case <-timeout.C:
				t.Fatal("WHIP did not subscribe or request a fresh keyframe")
			}
		}
	}
	publish := func(feed *media.Fanout, unit media.AccessUnit, pts int64) {
		t.Helper()
		unit.PTS90k, unit.DTS90k, unit.Received = pts, pts, time.Now()
		if err := feed.PublishUnit(unit); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(first.UnitsActive)

	decoder := &rtph264.Decoder{PacketizationMode: 1}
	if err := decoder.Init(); err != nil {
		t.Fatal(err)
	}
	var annexB bytes.Buffer
	var ssrc, lastTimestamp uint32
	var lastSequence uint16
	var gotPacket bool
	var arrival time.Time
	var longestGap, rebindGap, flushGap time.Duration
	clock := time.NewTicker(100 * time.Millisecond)
	defer clock.Stop()
	const framesPerPhase = 6
	for phase, sample := range []struct {
		feed  *media.Fanout
		units []media.AccessUnit
	}{{first, original}, {replacement, masked}, {replacement, widerMask}} {
		switch phase {
		case 1:
			output.ReplaceInput(replacement)
			waitFor(replacement.UnitsActive)
			if first.Active() {
				t.Fatal("WHIP did not release the original input on rebind")
			}
			publish(first, original[0], 180000)
		case 2:
			replacement.Flush()
		}
		if phase != 0 {
			// Begin in the middle of a GOP. The existing decoder must not
			// receive an old picture or a P-frame before the new IDR.
			epoch := sample.feed.KeyframeEpoch()
			publish(sample.feed, sample.units[1], 9000)
			waitFor(func() bool { return sample.feed.KeyframeEpoch() > epoch })
		}
		for n, unit := range sample.units[:framesPerPhase] {
			select {
			case <-clock.C:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			pts := int64(n) * 9000
			if phase == 0 {
				pts += 90000
			}
			unit.Discontinuity = phase == 2 && n == 0
			publish(sample.feed, unit, pts)
			for {
				select {
				case <-ctx.Done():
					t.Fatalf("WHIP stalled in phase %d at frame %d", phase, n)
				case packet := <-packets:
					if gotPacket && (packet.SSRC != ssrc || packet.SequenceNumber != lastSequence+1) {
						t.Fatalf("WHIP changed SSRC or lost a packet in phase %d", phase)
					}
					ssrc, lastSequence, gotPacket = packet.SSRC, packet.SequenceNumber, true
					au, err := decoder.Decode(packet)
					if err == rtph264.ErrMorePacketsNeeded {
						continue
					}
					if err != nil {
						t.Fatalf("invalid RTP in phase %d: %v", phase, err)
					}
					if h264.IsRandomAccess(au) != (n == 0) {
						t.Fatalf("unexpected picture type in phase %d at frame %d", phase, n)
					}
					now := time.Now()
					if !arrival.IsZero() {
						gap := now.Sub(arrival)
						longestGap = max(longestGap, gap)
						if n == 0 && phase == 1 {
							rebindGap = gap
						} else if n == 0 {
							flushGap = gap
						}
						delta := int32(packet.Timestamp - lastTimestamp)
						if delta <= 0 || n != 0 && delta != 9000 {
							t.Fatalf("WHIP RTP clock moved by %d in phase %d at frame %d", delta, phase, n)
						}
					}
					arrival, lastTimestamp = now, packet.Timestamp
					for _, nal := range au {
						annexB.Write([]byte{0, 0, 0, 1})
						annexB.Write(nal)
					}
				}
				break
			}
		}
		if posts, deletes := counts(); posts != 1 || deletes != 0 {
			t.Fatalf("WHIP resource changed in phase %d: %d POST, %d DELETE", phase, posts, deletes)
		}
	}
	if longestGap > time.Second {
		t.Fatalf("WHIP gap %s exceeded 1 second", longestGap)
	}
	const frameBytes = whipFixtureWidth * whipFixtureHeight
	pixels := decodeWHIPFixture(t, ctx, ffmpeg, &annexB, 3*framesPerPhase)
	var previous []byte
	for phase, blackRegions := range [][2]bool{{false, false}, {true, false}, {true, true}} {
		for n := range framesPerPhase {
			frame := pixels[(phase*framesPerPhase+n)*frameBytes:][:frameBytes]
			for region, left := range []int{24, 56} {
				wantBlack := blackRegions[region]
				for y := 24; y < 40; y++ {
					for _, luma := range frame[y*whipFixtureWidth+left:][:16] {
						if wantBlack && luma >= 24 || !wantBlack && luma <= 200 {
							t.Fatalf("wrong privacy pixels in phase %d at frame %d, region %d, luma %d", phase, n, region, luma)
						}
					}
				}
			}
			moving := frame[56*whipFixtureWidth:]
			if bytes.Equal(previous, moving) {
				t.Fatalf("WHIP froze outside the mask in phase %d at frame %d", phase, n)
			}
			previous = moving
		}
	}
	output.Close()
	if posts, deletes := counts(); posts != 1 || deletes != 1 || replacement.Active() {
		t.Fatalf("WHIP did not release the resource and input: %d POST, %d DELETE", posts, deletes)
	}
	t.Logf("decoded %d changing H.264 frames on one WHIP session, maximum gap %s (rebind %s, mask update %s)",
		3*framesPerPhase, longestGap.Round(time.Millisecond), rebindGap.Round(time.Millisecond), flushGap.Round(time.Millisecond))
}
