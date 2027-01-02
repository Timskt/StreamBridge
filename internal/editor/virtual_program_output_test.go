//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestVirtualSourceOutputSharesProtectedInsertion(t *testing.T) {
	f := newLiveAssetFixture(t)
	const program, filter, clip = "program", "protected", "insert.mp4"
	f.clip(clip, "blue")
	channel := config.Source{ID: program, IdleTimeoutSecs: 1,
		VirtualSource: &config.VirtualSource{
			Width: assetLiveWidth, Height: assetLiveHeight, FPS: 10, Audio: "g711a", BitrateKbps: 512,
			Playlist: []config.VirtualItem{{Source: "camera", DurationMS: 60000}},
		},
	}
	f.config.Sources = append([]config.Source{channel}, f.config.Sources...)
	f.addRoute(config.Filter{ID: filter,
		Layers: []config.FilterLayer{
			{Type: "video", File: clip, FullFrame: true, Appearance: &config.AppearanceRule{ID: "clip", Mode: "manual", Playback: "once"}},
			{Type: "mask", Width: 24, Height: 24},
		},
	})
	first := f.config.Sources[0].RTSPOutputs[0]
	second := first
	second.Path = "program-alt"
	f.config.Sources[0].RTSPOutputs = []config.RTSPOutput{first, second}
	f.start()
	web := f.api.server
	primaryStarted := time.Now()
	primary := startMotionReader(t, f.port, first.Path)
	peerStarted := time.Now()
	peer := startMotionReader(t, f.port, second.Path)
	waitAssetLive(t, "both outputs need camera pictures before insertion", 5*time.Second, func() bool {
		return primary.count() >= 10 && peer.count() >= 10
	})
	_, current := web.gateway.ProgramStatus(program)
	branches := web.gateway.ProcessingStatus()
	if current == nil || current.EncoderPID == 0 || current.EncoderStarts != 1 || len(branches) != 1 || branches[0].Source != program ||
		branches[0].Filter != filter || branches[0].PID == 0 || branches[0].Starts != 1 {
		t.Fatalf("expected one shared channel encoder and one shared output filter: %+v, %+v", current, branches)
	}
	body, err := json.Marshal(app.AppearanceCommand{Source: program, Filter: filter, Rule: "clip", Action: "trigger"})
	if err != nil {
		t.Fatal(err)
	}
	reply := httptest.NewRecorder()
	web.ServeHTTP(reply, assetRequest(web, "/api/appearance", http.MethodPost, body))
	if reply.Code != http.StatusOK {
		t.Fatalf("appearance trigger returned HTTP %d", reply.Code)
	}
	waitAssetLive(t, "inserted clip did not finish", 8*time.Second, func() bool {
		state, err := web.gateway.AppearanceStatus(program, filter)
		return err == nil && len(state.Appearances) == 1 && state.Appearances[0].Reason == "playback_ended"
	})
	before := [2]int{primary.count(), peer.count()}
	waitAssetLive(t, "both outputs need recovered pictures after EOF", 4*time.Second, func() bool {
		return primary.count() >= before[0]+10 && peer.count() >= before[1]+10
	})
	_, after := web.gateway.ProgramStatus(program)
	if after == nil || after.EncoderPID != current.EncoderPID || after.EncoderStarts != current.EncoderStarts {
		t.Fatal("an output appearance restarted the source program")
	}
	primary.client.Close()
	count := peer.count()
	waitAssetLive(t, "closing the first path stopped the second", 3*time.Second, func() bool { return peer.count() >= count+5 })
	closing := time.Now()
	peer.client.Close()
	assertProgramInsertionPixels(t, first.Path, primary, primaryStarted)
	assertProgramInsertionPixels(t, second.Path, peer, peerStarted)
	f.requireRetired()
	waitAssetLive(t, "shared channel encoder did not return to idle", 5*time.Second, func() bool {
		state, final := web.gateway.ProgramStatus(program)
		return state == "idle" && final != nil && final.EncoderPID == 0
	})
	t.Logf("one upstream PLAY, shared encoder, filter and upstream session retired in %v", time.Since(closing))
}

func assertProgramInsertionPixels(t *testing.T, path string, reader *motionReader, started time.Time) {
	t.Helper()
	video, pixels := decodeAssetRTSP(t, path, reader)
	const frameBytes = assetLiveWidth * assetLiveHeight * 3
	const motionStart = assetLiveWidth * 100 * 3
	var counts, changes [3]int
	var previous []byte
	phase := 0
	for i := range video {
		frame := pixels[i*frameBytes : (i+1)*frameBytes]
		probe := frame[(48*assetLiveWidth+56)*3:]
		next := phase
		switch r, g, b := probe[0], probe[1], probe[2]; {
		case b > 167 && r < 95 && g < 130 && phase < 2:
			next = 1
		case r > 170 && g > 170 && b > 170:
			if phase == 1 {
				next = 2
			}
		default:
			t.Fatalf("%s picture %d has unexpected colour in phase %d: %v", path, i, phase, probe[:3])
		}
		for y := 4; y < 20; y++ {
			for x := 4 * 3; x < 20*3; x++ {
				if frame[y*assetLiveWidth*3+x] > 24 {
					t.Fatalf("%s picture %d exposed protected pixels", path, i)
				}
			}
		}
		counts[next]++
		if previous != nil && next == phase && !bytes.Equal(previous, frame[motionStart:]) {
			changes[next]++
		}
		phase, previous = next, frame[motionStart:]
	}
	for i := range counts {
		if counts[i] < 8 || changes[i] < 5 {
			t.Fatalf("%s lost live, inserted or recovered pictures: counts %v, changes %v", path, counts, changes)
		}
	}
	t.Logf("%s connect to first picture %v, live/inserted/recovered pictures %v, changed %v, privacy mask held on all pictures",
		path, video[0].at.Sub(started), counts, changes)
}
