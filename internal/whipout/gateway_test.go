//go:build !lite && !liteweb

package whipout_test

import (
	"bytes"
	"context"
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

func TestGatewayWHIPPausesAndResumesLiveRTP(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 24*time.Second)
	defer cancel()
	raw, err := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x96:rate=10",
		"-frames:v", "10", "-an", "-c:v", "libx264", "-profile:v", "baseline", "-level:v", "3.1", "-threads", "1", "-preset", "ultrafast",
		"-g", "10", "-bf", "0", "-x264-params", "aud=1:repeat-headers=1:scenecut=0", "-f", "h264", "pipe:1").Output()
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
		command := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-threads", "1", "-f", "h264", "-i", "pipe:0",
			"-frames:v", "4", "-an", "-threads", "1", "-pix_fmt", "gray", "-f", "rawvideo", "pipe:1")
		command.Stdin = &annexB
		pixels, err := command.Output()
		const frameBytes = 160 * 96
		if err != nil || len(pixels) != 4*frameBytes {
			t.Fatalf("WHIP did not decode four complete frames: %d bytes, %v", len(pixels), err)
		}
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
