//go:build !lite && !liteweb

package gb28181

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
	"streambridge/internal/source"
)

func TestFilteredH265ToGBDecodedPlayback(t *testing.T) {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	encoders, err := exec.Command(ff, "-hide_banner", "-encoders").Output()
	if err != nil || !bytes.Contains(encoders, []byte("libx264")) || !bytes.Contains(encoders, []byte("libx265")) {
		t.Skip("FFmpeg libx264 or libx265 encoder unavailable")
	}
	t.Setenv("STREAMBRIDGE_FFMPEG", ff)

	const gop = 25
	const framesPerCall = 16
	units, _ := playbackSampleH265(t, ff, "320x240", gop)
	camera, address := startPlaybackRTSPCamera(t, units[0])
	input := media.NewLimitedFanout(media.Limits{QueueSize: 256, MaxSessions: 1})
	sourceContext, stopSource := context.WithCancel(t.Context())
	defer stopSource()
	rtspSource := &source.RTSPSource{ID: "filtered-hevc", URL: address, Transport: "tcp", Fanout: input, MinDelay: 10 * time.Millisecond, MaxDelay: 20 * time.Millisecond}
	sourceResult := make(chan error, 1)
	go func() { sourceResult <- rtspSource.Run(sourceContext) }()
	select {
	case <-camera.playStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("RTSP source did not issue PLAY")
	}
	output := media.NewLimitedFanout(media.Limits{QueueSize: 96, MaxSessions: 1})
	spec := config.Filter{ID: "hevc-transcode", Encoder: "libx264", Width: 320, Height: 240, FPS: 25, BitrateKbps: 600, GOP: gop}
	filterContext, stopFilter := context.WithCancel(t.Context())
	defer stopFilter()
	go filter.RunLimitedWithClock(filterContext, spec, input, output, nil, nil)

	p := startPlatformWithFanout(t, 0, 2*time.Second, output)
	registered := sip.NewResponseFromRequest(p.read(t).(*sip.Request), 200, "OK", nil)
	registered.AppendHeader(sip.NewHeader("Expires", "600"))
	p.send(t, registered)
	// The fake RTSP camera starts in the middle of a GOP before a viewer joins.
	for index := 0; index < 7; index++ {
		camera.publish(t, playbackRTSPFrame{nalus: units[index].NALUs, videoTimestamp: uint32(index * 3600), audioTimestamp: uint32(index * 320)})
		waitForSourceFrames(t, rtspSource, uint64(index+1))
	}
	udp := listenUDPAt(t, 0)
	defer udp.Close()
	p.invite(t, "filtered-hevc", sip.GenerateBranch(), udp)
	local, _ := p.expect(t, sip.INVITE, 200).To().Params.Get("tag")
	p.send(t, p.request(sip.ACK, "filtered-hevc", local, sip.GenerateBranch(), 42))
	deadline := time.Now().Add(2 * time.Second)
	for !input.UnitsActive() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !input.UnitsActive() {
		t.Fatal("filter did not subscribe to the H.265 input")
	}

	const totalInputFrames = 26 + framesPerCall
	for index := 7; index < totalInputFrames; index++ {
		camera.publish(t, playbackRTSPFrame{nalus: units[index%gop].NALUs, videoTimestamp: uint32(index * 3600), audioTimestamp: uint32(index * 320)})
		waitForSourceFrames(t, rtspSource, uint64(index+1))
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snapshot := p.manager.Snapshot().Sources[0].Targets[0]
		if snapshot.VideoFrames >= framesPerCall {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if snapshot := p.manager.Snapshot().Sources[0].Targets[0]; snapshot.VideoFrames < framesPerCall {
		t.Fatalf("filtered output did not reach the GB session: frames=%d media_errors=%d sessions=%d input_units=%t output_active=%t",
			snapshot.VideoFrames, snapshot.MediaErrors, snapshot.Sessions, input.UnitsActive(), output.Active())
	}
	capture := playbackCapture{conn: udp}
	var timestamps []uint32
	for range framesPerCall {
		timestamps = append(timestamps, capture.receiveNextVideo(t))
	}
	for index := 1; index < len(timestamps); index++ {
		if timestamps[index] <= timestamps[index-1] {
			t.Fatalf("filtered RTP timestamps did not increase: %v", timestamps)
		}
	}

	hashes := playbackPictures(t, ff, "mpeg", capture.ps)
	if len(hashes) != framesPerCall {
		t.Fatalf("filtered GB output decoded %d pictures, want %d", len(hashes), framesPerCall)
	}
	for index := 1; index < len(hashes); index++ {
		if hashes[index] == hashes[index-1] {
			t.Fatalf("filtered GB output froze at frame %d", index)
		}
	}
	if !bytes.Contains(capture.ps, bytes.Repeat([]byte{0xff}, 160)) {
		t.Fatal("filtered GB output did not retain G.711 μ-law payload in PS")
	}

	p.send(t, p.request(sip.BYE, "filtered-hevc", local, sip.GenerateBranch(), 43))
	p.expect(t, sip.BYE, 200)
	target := p.manager.Snapshot().Sources[0].Targets[0]
	if output.Active() || target.Sessions != 0 || target.VideoFrames < framesPerCall || target.ACKTimeouts+target.MediaErrors != 0 {
		t.Fatalf("filtered GB playback counters did not settle after BYE: active=%t sessions=%d video_frames=%d ACK_timeouts=%d media_errors=%d",
			output.Active(), target.Sessions, target.VideoFrames, target.ACKTimeouts, target.MediaErrors)
	}
	if input.Overflows() != 0 || output.Overflows() != 0 {
		t.Fatalf("unexpected filter fanout overflow: input=%d output=%d", input.Overflows(), output.Overflows())
	}
	p.cancel()
	p.register(t)
	stopFilter()
	stopSource()
	if err := <-sourceResult; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("filtered HEVC RTSP source stopped with %v", err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for input.UnitsActive() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if input.UnitsActive() {
		t.Fatal("filter shutdown left an H.265 input subscription active")
	}
	t.Logf("fake RTSP H.265 Main → source → shared H.264 filter → GB SIP/PS/RTP: decoded %d changing frames with G.711 μ-law after GOP-midstream join", len(hashes))
}
