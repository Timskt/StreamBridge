//go:build !lite && !liteweb

package editor

import (
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestCanvasWidgetSolidSignalRTSP(t *testing.T) {
	f := newLiveAssetFixture(t)
	f.config.Sources = []config.Source{{ID: "signal", OnDemand: true, IdleTimeoutSecs: 1, VirtualSource: &config.VirtualSource{
		Signal: "solid", Background: "#616161", Width: assetLiveWidth, Height: assetLiveHeight, FPS: 10, BitrateKbps: 256, Audio: "g711a",
	}}}
	f.addRoute(config.Filter{ID: "panel", Layers: []config.FilterLayer{
		{Type: "widget", Width: 240, Height: 96, Widget: &config.CanvasWidget{Kind: "progress", Variable: "business:load", Title: "Load", Unit: "%", RefreshMS: 500}},
		{Type: "mask", X: 220, Y: 8, Width: 48, Height: 72},
	}})
	f.start()
	gateway := f.api.server.gateway
	r := startMotionReader(t, f.port, "panel")
	waitAssetLive(t, "missing solid canvas", 5*time.Second, func() bool { return r.count() >= 10 })
	initial := gateway.ProcessingStatus()
	if len(initial) != 1 || initial[0].PID == 0 || initial[0].Starts != 1 {
		t.Fatal("the panel did not start a single on-demand worker")
	}
	update := func(raw string) {
		t.Helper()
		result := variableResponse(t, f.api.server, http.MethodPost, "/api/variables", raw)
		if result.Code != http.StatusOK {
			t.Fatalf("variable update returned HTTP %d", result.Code)
		}
	}
	update(`{"operation":"set","namespace":"business","key":"load","type":"number","value":25,"ttl_seconds":30}`)
	waitAssetLive(t, "canvas stopped before second update", 4*time.Second, func() bool { return r.count() >= 26 })
	update(`{"operation":"set","namespace":"business","key":"load","type":"number","value":82,"ttl_seconds":2}`)
	updated := time.Now()
	waitAssetLive(t, "canvas stopped before TTL expired", 6*time.Second, func() bool { return r.count() >= 63 })
	current := gateway.ProcessingStatus()
	if len(current) != 1 || current[0].PID != initial[0].PID || current[0].Starts != 1 {
		t.Fatal("updating the solid canvas restarted the panel")
	}
	r.client.Close()
	video, pixels := decodeAssetRTSP(t, "solid+panel", r)
	const frameSize = assetLiveWidth * assetLiveHeight * 3
	var counts [4]int
	var phase int
	var expiredAfter time.Duration
	for i, packet := range video {
		picture := pixels[i*frameSize : (i+1)*frameSize]
		for y := 14; y < 72; y += 4 {
			for x := 226; x < 262; x += 4 {
				p := picture[(y*assetLiveWidth+x)*3:]
				if max(p[0], p[1], p[2]) > 24 {
					t.Fatalf("protected pixels exposed in frame %d", i)
				}
			}
		}
		var bar int
		for y := 60; y < 78; y++ {
			for x := 8; x < 210; x++ {
				p := picture[(y*assetLiveWidth+x)*3:]
				if p[1] > 140 && int(p[1])-int(p[0]) > 42 {
					bar = max(bar, x)
				}
			}
		}
		switch {
		case bar == 0 && phase == 0:
		case bar >= 59 && bar <= 67 && phase <= 1:
			phase = 1
		case bar >= 187 && bar <= 194 && (phase == 1 || phase == 2):
			phase = 2
		case bar == 0 && phase >= 2:
			if phase == 2 {
				expiredAfter = packet.at.Sub(updated)
			}
			phase = 3
		default:
			t.Fatalf("unexpected progress value or backwards change in frame %d, phase %d, rightmost pixel %d", i, phase, bar)
		}
		counts[phase]++
	}
	if expiredAfter < 1800*time.Millisecond || expiredAfter > 3200*time.Millisecond || min(counts[0], counts[1], counts[2], counts[3]) < 5 {
		t.Fatalf("unexpected decoded states %v, first empty frame after %v", counts, expiredAfter)
	}
	t.Logf("empty, 25%%, 82%%, expired frames: %v, TTL cleared after %v", counts, expiredAfter)
	waitAssetLive(t, "virtual canvas or panel encoder remained active", 16*time.Second, func() bool {
		branches := gateway.ProcessingStatus()
		sources := gateway.Monitor.Current().Sources
		if len(branches) != 1 || branches[0].PID != 0 || branches[0].State != "idle" || len(sources) != 1 || sources[0].VirtualProgram == nil {
			return false
		}
		program := sources[0].VirtualProgram
		return program.EncoderPID == 0 && program.EncoderStarts == 1 && sources[0].State == "idle"
	})
	if entries, err := filepath.Glob(filepath.Join(f.scratch, "streambridge-filter-*")); err != nil || len(entries) != 0 || f.camera.plays.Load() != 0 {
		t.Fatal("panel retained temporary files or opened an unrelated camera")
	}
}
