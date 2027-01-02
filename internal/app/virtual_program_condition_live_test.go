//go:build !lite && !liteweb

package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/emiago/sipgo/sip"

	"streambridge/internal/config"
)

func TestIndependentProgramsKeepGBDialogsAndMediaIsolated(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	root := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", root)
	t.Setenv("STREAMBRIDGE_FFMPEG", ffmpeg)
	t.Setenv("STREAMBRIDGE_FFPROBE", ffprobe)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	for i, shade := range []string{"blue", "yellow"} {
		pattern := fmt.Sprintf("testsrc2=s=160x96:r=10:d=8,drawbox=x=0:y=0:w=160:h=16:color=%s:t=fill", shade)
		fixture := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "lavfi", "-i", pattern,
			"-an", "-c:v", "libx264", "-threads", "1", "-g", "10", "-bf", "2", filepath.Join(root, fmt.Sprintf("motion-%d.mp4", i)))
		if out, err := fixture.CombinedOutput(); err != nil {
			t.Fatalf("generate local pictures: %v (%s)", err, out)
		}
	}
	sipAddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: freeUDPPort(t)}
	registrars := [2]assetTestPlatform{
		{t: t, udp: virtualUDP(t), sipAddr: sipAddr, suffix: "-main"},
		{t: t, udp: virtualUDP(t), sipAddr: sipAddr, suffix: "-local"},
	}
	// This is the same configuration as duplicating the programme content in
	// the workbench, then creating fresh GB targets in the respective channels.
	original := config.VirtualSource{Width: 160, Height: 96, FPS: 10, BitrateKbps: 300, Playlist: []config.VirtualItem{{
		File: "motion-0.mp4", Condition: &config.AppearanceCondition{Key: "business:base", Operator: "exists"},
	}}}.WithDefaults()
	clone := original.WithDefaults()
	const override = "business:local-override"
	clone.Playlist = append([]config.VirtualItem{{File: "motion-1.mp4", Condition: &config.AppearanceCondition{Key: override, Operator: "eq", Value: "true"}}}, clone.Playlist...)
	clone.Playlist[1].Condition = &config.AppearanceCondition{Not: &config.AppearanceCondition{Key: override, Operator: "eq", Value: "true"}}
	cfg := config.Config{LogLevel: "error", SIP: config.SIPConfig{ListenAddress: sipAddr.String(), RTPListenIP: "127.0.0.1"}}
	for i, spec := range []*config.VirtualSource{&original, &clone} {
		suffix := registrars[i].suffix
		cfg.Sources = append(cfg.Sources, config.Source{ID: fmt.Sprintf("channel-%d", i+1), VirtualSource: spec, IdleTimeoutSecs: 1,
			Targets: []config.Platform{{ID: fmt.Sprintf("peer-%d", i+1), Server: registrars[i].udp.LocalAddr().String(), ServerID: "server" + suffix, Domain: "test",
				DeviceID: "asset-device" + suffix, ChannelID: "asset-video" + suffix, Username: rand.Text(), Password: rand.Text()}}})
	}
	cfg = cfg.WithDefaults()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	gateway := &Gateway{ctx: ctx, level: new(slog.LevelVar)}
	if err := gateway.configure(&cfg); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- gateway.runManager(cancel) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(4 * time.Second):
			t.Error("gateways did not stop after GB BYE")
		}
	}()
	for i := range registrars {
		registrars[i].register()
	}
	set := func(key, raw string) {
		gateway.UpdateAppearanceVariable(key, AppearanceValue{JSON: []byte(raw), ExpiresAt: time.Now().Add(time.Minute)})
	}
	set("business:base", "true")
	set(override, "false")
	a, b := gateway.inputs["channel-1"].virtual, gateway.inputs["channel-2"].virtual
	if a.Starts()+b.Starts() != 0 {
		t.Fatal("encoding started before demand")
	}
	rtp := virtualUDP(t)
	if err := rtp.SetReadDeadline(time.Now().Add(12 * time.Second)); err != nil {
		t.Fatal(err)
	}
	first := &privateGBCall{assetTestPlatform: registrars[0], id: "root", ssrc: 100000011}
	second := &privateGBCall{assetTestPlatform: registrars[1], id: "clone", ssrc: 100000012}
	first.invite(rtp, 200)
	first.ack()
	for len(first.video) < 4 {
		receivePrivateGB(t, rtp, first)
	}
	firstPID := a.PID()
	if firstPID == 0 || a.Starts() != 1 || b.Starts() != 0 {
		t.Fatal("first GB demand started the clone or failed to start the original")
	}
	second.invite(rtp, 200)
	second.ack()
	for len(second.video) < 4 {
		receivePrivateGB(t, rtp, first, second)
	}
	before := len(first.video)
	if b.PID() == 0 || b.PID() == firstPID {
		t.Fatal("independent schedule failed to get its own encoder")
	}
	set(override, "true")
	for len(second.video) < 14 {
		receivePrivateGB(t, rtp, first, second)
	}
	if a.PID() != firstPID || a.Starts() != 1 || b.Starts() != 2 || len(first.video) < before+6 {
		t.Fatal("an independent programme edit restarted the original or failed to switch the clone")
	}
	second.send(second.message(sip.BYE, 2))
	second.expectResponse(200, sip.BYE)
	post := len(first.video) + 3
	for len(first.video) < post {
		receivePrivateGB(t, rtp, first, second)
	}
	first.send(first.message(sip.BYE, 2))
	first.expectResponse(200, sip.BYE)
	for _, call := range []*privateGBCall{first, second} {
		pictures := decodeProgramBindings(t, ctx, ffmpeg, "mpeg", call.program.Bytes(), len(call.video))
		var blue, yellow, changed int
		var gap time.Duration
		for i, picture := range pictures {
			switch y := picture[8*160+80]; {
			case y < 85:
				if yellow > 0 {
					t.Fatal("a revoked programme picture reappeared on the clone")
				}
				blue++
			case y > 185:
				yellow++
			default:
				t.Fatalf("unexpected programme marker Y=%d", y)
			}
			if i > 0 {
				if call.video[i].pts-call.video[i-1].pts != 9000 {
					t.Fatal("GB RTP timestamp discontinuity")
				}
				gap = max(gap, call.video[i].at.Sub(call.video[i-1].at))
				if !bytes.Equal(picture, pictures[i-1]) {
					changed++
				}
			}
		}
		if blue < 4 || changed < len(pictures)-3 || len(call.audio) != 0 || gap > 600*time.Millisecond {
			t.Fatalf("%s media: %d blue, %d yellow, %d distinct changes, %d audio, longest gap %s", call.id, blue, yellow, changed, len(call.audio), gap)
		}
		if call == first && yellow != 0 || call == second && yellow < 6 {
			t.Fatalf("%s received the wrong programme: %d blue, %d yellow", call.id, blue, yellow)
		}
		t.Logf("%s decoded %d blue, %d yellow, %d changes, first %s, max gap %s", call.id, blue, yellow, changed, call.video[0].at.Sub(call.acked), gap)
	}
	for deadline := time.Now().Add(4 * time.Second); a.PID() != 0 || b.PID() != 0; {
		if time.Now().After(deadline) {
			t.Fatal("encoding continued after both BYEs")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	for i := range registrars {
		registrars[i].register()
	}
}
