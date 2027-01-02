//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

const (
	assetLiveWidth  = 320
	assetLiveHeight = 180
)

type liveAssetFixture struct {
	api     replacementAPI
	dir     string
	scratch string
	port    int
	config  config.Config
	camera  *directorCamera
}

// Tests keep FFmpeg staging in a per-test directory. Chromium's Unix-domain
// process socket needs a shorter scratch path than nested Go test names allow.
var browserScratchRoot = os.TempDir()

func browserProcessEnv() []string {
	return append(os.Environ(), "TMPDIR="+browserScratchRoot, "TMP="+browserScratchRoot, "TEMP="+browserScratchRoot)
}

func newLiveAssetFixture(t *testing.T) liveAssetFixture {
	t.Helper()
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is required for the asset playback regression", tool)
		}
	}
	dir, scratch := t.TempDir(), t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, scratch)
	}
	units, format := movingFixture(t, assetLivePattern("white", 5))
	url, camera := startDirectorCamera(t, format, units, true)
	port := loopbackPort(t)
	cfg := config.Config{RTSPListen: fmt.Sprintf("127.0.0.1:%d", port), LogLevel: "warn", FilterMaxWorkers: 3,
		Sources: []config.Source{{ID: "camera", URL: url, RTSPTransport: "tcp", OnDemand: true, IdleTimeoutSecs: 1}}}
	return liveAssetFixture{replacementAPI{t, testEditor(t)}, dir, scratch, port, cfg, camera}
}

func assetLivePattern(fill string, seconds int) string {
	return fmt.Sprintf("testsrc2=s=%dx%d:r=10:d=%d,drawbox=x=0:y=0:w=iw:h=90:color=%s:t=fill", assetLiveWidth, assetLiveHeight, seconds, fill)
}

func (f *liveAssetFixture) clip(file, fill string) {
	t := f.api.t
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", assetLivePattern(fill, 4),
		"-an", "-c:v", "libx264", "-threads", "1", "-g", "5", "-bf", "2", "-y", filepath.Join(f.dir, file))
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("encode local clip: %v (%s)", err, bytes.TrimSpace(output))
	}
}

func (f *liveAssetFixture) picture(file string, fill color.Color) {
	t := f.api.t
	t.Helper()
	out, err := os.Create(filepath.Join(f.dir, file))
	if err != nil {
		t.Fatal(err)
	}
	picture := image.NewRGBA(image.Rect(0, 0, 96, 64))
	draw.Draw(picture, picture.Bounds(), image.NewUniform(fill), image.Point{}, draw.Src)
	err = png.Encode(out, picture)
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("write local image: %v, close: %v", err, closeErr)
	}
}

func (f *liveAssetFixture) addRoute(filter config.Filter) {
	filter.Width, filter.Height, filter.FPS, filter.GOP, filter.BitrateKbps = assetLiveWidth, assetLiveHeight, 10, 5, 512
	f.config.Filters = append(f.config.Filters, filter)
	outputs := &f.config.Sources[0].RTSPOutputs
	*outputs = append(*outputs, config.RTSPOutput{Path: filter.ID, Filter: filter.ID, Username: "reader", Password: "local-test-password"})
}

func (f *liveAssetFixture) start() func() {
	t, editor := f.api.t, f.api.server
	t.Helper()
	raw := historyYAML(t, f.config)
	if err := os.WriteFile(editor.path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return stopHistoryGateway(t, editor, raw)
}

func (f *liveAssetFixture) revision() string {
	t := f.api.t
	t.Helper()
	_, revision, err := f.api.server.read()
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func (f *liveAssetFixture) save(input assetReplacementRequest) {
	t := f.api.t
	t.Helper()
	var result document
	f.api.post(input, http.StatusOK, &result)
	if result.Application != "applied" || result.Revision == input.Revision || result.Revision != f.revision() {
		t.Fatal("asset commit did not publish the applied revision")
	}
}

func (f *liveAssetFixture) requireFiles(want ...string) {
	t := f.api.t
	t.Helper()
	disk, _, err := f.api.server.read()
	if err != nil {
		t.Fatal(err)
	}
	runtime, ok := f.api.server.gateway.ConfigSnapshot()
	if !ok {
		t.Fatal("missing running configuration")
	}
	for _, cfg := range []config.Config{disk, runtime} {
		var files []string
		for _, filter := range cfg.Filters {
			for _, layer := range filter.AllLayers() {
				if layer.Type == "video" || layer.Type == "image" {
					files = append(files, layer.File)
				}
			}
		}
		if !slices.Equal(files, want) {
			t.Fatalf("configuration references %v, want %v", files, want)
		}
	}
}

func waitAssetLive(t *testing.T, label string, timeout time.Duration, check func() bool) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for !check() {
		select {
		case <-deadline.C:
			t.Fatal(label)
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-poll.C:
		}
	}
}

func (f *liveAssetFixture) director(filter, action string) app.AppearanceStatus {
	t, editor := f.api.t, f.api.server
	t.Helper()
	res := httptest.NewRecorder()
	if action == "" {
		editor.ServeHTTP(res, assetRequest(editor, "/api/appearance?source=camera&filter="+filter, http.MethodGet, nil))
	} else {
		body, err := json.Marshal(app.AppearanceCommand{Source: "camera", Filter: filter, Action: action, Rule: "clip"})
		if err != nil {
			t.Fatal(err)
		}
		editor.ServeHTTP(res, assetRequest(editor, "/api/appearance", http.MethodPost, body))
	}
	var result struct{ Current app.DirectorStatus }
	if res.Code != http.StatusOK || json.Unmarshal(res.Body.Bytes(), &result) != nil || len(result.Current.Appearances) != 1 {
		t.Fatalf("%s appearance %q returned HTTP %d or missing rule", filter, action, res.Code)
	}
	return result.Current.Appearances[0]
}

func (f *liveAssetFixture) requireRetired(readers ...*motionReader) {
	t := f.api.t
	t.Helper()
	if plays := f.camera.plays.Load(); plays != 1 {
		t.Fatalf("asset replacement opened %d upstream sessions, want 1", plays)
	}
	for _, reader := range readers {
		reader.client.Close()
	}
	if err := f.camera.waitForNoSessions(14 * time.Second); err != nil {
		t.Fatal(err)
	}
	waitAssetLive(t, "encoder retained after last reader disconnected", 5*time.Second, func() bool {
		for _, branch := range f.api.server.gateway.ProcessingStatus() {
			if branch.PID != 0 || branch.State != "idle" {
				return false
			}
		}
		return true
	})
	if entries, err := filepath.Glob(filepath.Join(f.scratch, "streambridge-filter-*")); err != nil || len(entries) != 0 {
		t.Fatalf("private encoder staging remains: %d directories, %v", len(entries), err)
	}
}

func TestAssetReplacementLiveSharedScenes(t *testing.T) {
	f := newLiveAssetFixture(t)
	const oldFile, newFile, forkFile = "old.mp4", "new.mp4", "fork.mp4"
	f.clip(oldFile, "red")
	f.clip(newFile, "blue")
	f.clip(forkFile, "green")
	mask := config.FilterLayer{Type: "mask", Width: 24, Height: 24}
	makeLayers := func(rule config.AppearanceRule) []config.FilterLayer {
		return []config.FilterLayer{{Type: "video", FullFrame: true, File: oldFile, Appearance: &rule}, mask}
	}
	const first, second, timed = "first", "second", "timed"
	manual := config.AppearanceRule{ID: "clip", Mode: "manual", Playback: "once"}
	for _, id := range []string{first, second} {
		f.addRoute(config.Filter{ID: id, DirectorScenes: []config.DirectorScene{{ID: "insert", Audio: "camera", Layers: makeLayers(manual)}}})
	}
	// Leave room for the initial negotiation and both media probes. Match a
	// calendar window that cannot expire during the two interval occurrences.
	startAt := time.Now().Add(4 * time.Second)
	calendar := config.Schedule{TimeZone: "UTC", Start: startAt.UTC().Add(-time.Minute).Format("15:04"), End: startAt.UTC().Add(2 * time.Minute).Format("15:04"),
		Days: []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}}
	periodic := config.AppearanceRule{ID: "clip", Mode: "interval", Playback: "once", IntervalSeconds: 9, StartAt: startAt.UTC().Format(time.RFC3339Nano)}
	f.addRoute(config.Filter{ID: timed, Scenes: []config.FilterScene{{Schedule: calendar, Layers: makeLayers(periodic)}}})
	stop := f.start()
	readers := []*motionReader{startMotionReader(t, f.port, first), startMotionReader(t, f.port, second), startMotionReader(t, f.port, timed)}
	type readerExit struct {
		route string
		err   error
	}
	exits := make(chan readerExit, len(readers))
	for i, id := range []string{first, second, timed} {
		go func() { exits <- readerExit{id, readers[i].client.Wait()} }()
	}
	t.Cleanup(func() {
		if t.Failed() {
			for i, branch := range f.api.server.gateway.ProcessingStatus() {
				t.Logf("end of run branch %d (%s): state=%s starts=%d output=%d, received %d", i, branch.Filter, branch.State, branch.Starts, branch.OutputFrames, readers[i].count())
			}
			for len(exits) > 0 {
				exit := <-exits
				t.Logf("route %s disconnected: %v", exit.route, sanitizeLocalRTSPError(exit.err))
			}
		}
	})
	revision := f.revision()
	var inspected assetReplacementView
	f.api.post(assetReplacementRequest{Action: "inspect", Revision: revision, File: oldFile}, http.StatusOK, &inspected)
	if len(inspected.References) != 3 || inspected.Tracked {
		t.Fatal("shared clip did not expose two director and one scheduled reference")
	}
	replace := f.api.preview(assetReplacementRequest{Revision: revision, File: oldFile, Replacement: newFile, Mode: "all"}, 3)
	waitAssetLive(t, "initial camera picture missing", 4*time.Second, func() bool {
		return readers[0].count() >= 8 && readers[1].count() >= 8 && readers[2].count() >= 8
	})
	waitAssetLive(t, "scheduled clip did not activate", 5*time.Second, func() bool {
		return f.director(timed, "").Reason == "interval"
	})
	f.director(first, "trigger")
	f.director(second, "trigger")
	before := [3]int{readers[0].count(), readers[1].count(), readers[2].count()}
	waitAssetLive(t, "all old clips need to emit before hot replace", 3*time.Second, func() bool {
		return readers[0].count() >= before[0]+5 && readers[1].count() >= before[1]+5 && readers[2].count() >= before[2]+5
	})
	f.save(replace)
	publishedAt := time.Now()
	f.requireFiles(newFile, newFile, newFile)
	f.api.post(assetReplacementRequest{Action: "inspect", Revision: f.revision(), File: newFile}, http.StatusOK, &inspected)
	if !inspected.Tracked || len(inspected.Previous) != 1 || inspected.Previous[0].File != oldFile || !inspected.Previous[0].Active {
		t.Fatal("the operating asset remained unprotected after replacement")
	}
	ids := []string{first, second, timed}
	waitAssetLive(t, "old insertions did not end at natural EOF", 6*time.Second, func() bool {
		for _, id := range ids {
			if f.director(id, "").Reason != "playback_ended" {
				return false
			}
		}
		return !slices.Contains(f.api.server.gateway.ActiveAssetFiles(), oldFile)
	})
	ended := [3]int{readers[0].count(), readers[1].count(), readers[2].count()}
	waitAssetLive(t, "camera pictures did not continue after EOF", 3*time.Second, func() bool {
		return readers[0].count() >= ended[0]+8 && readers[1].count() >= ended[1]+8 && readers[2].count() >= ended[2]+8
	})
	f.director(first, "trigger")
	f.director(second, "trigger")
	waitAssetLive(t, "next interval did not select the replaced asset", 7*time.Second, func() bool {
		return f.director(timed, "").Reason == "interval"
	})
	secondInterval := readers[2].count()
	waitAssetLive(t, "the next interval did not send enough pictures", 4*time.Second, func() bool { return readers[2].count() >= secondInterval+20 })
	for i, reader := range readers {
		assertAssetPixels(t, ids[i], reader, publishedAt, false)
	}

	revision = f.revision()
	rollback := f.api.preview(assetReplacementRequest{Revision: revision, File: newFile, Replacement: oldFile, Mode: "rollback"}, 3)
	f.save(rollback)
	f.requireFiles(oldFile, oldFile, oldFile)
	revision = f.revision()
	f.api.post(assetReplacementRequest{Action: "inspect", Revision: revision, File: oldFile}, http.StatusOK, &inspected)
	selected := slices.IndexFunc(inspected.References, func(ref assetReference) bool { return ref.Kind == "director" && ref.Filter == first })
	if selected == -1 {
		t.Fatal("missing director reference for selective replacement")
	}
	fork := assetReplacementRequest{Revision: revision, File: oldFile, Replacement: forkFile, Mode: "selected", Selected: []int{selected}}
	outdated := f.api.preview(fork, 1)
	saved, err := os.ReadFile(f.api.server.path)
	if err != nil {
		t.Fatal(err)
	}
	f.clip(forkFile, "yellow")
	f.api.post(outdated, http.StatusConflict, nil)
	if after, err := os.ReadFile(f.api.server.path); err != nil || !bytes.Equal(saved, after) {
		t.Fatal("stale candidate partially wrote the YAML")
	}
	f.requireFiles(oldFile, oldFile, oldFile)
	f.save(f.api.preview(fork, 1))
	f.requireFiles(forkFile, oldFile, oldFile)

	f.requireRetired(readers...)
	restore := f.api.preview(assetReplacementRequest{Revision: f.revision(), File: forkFile, Replacement: oldFile, Mode: "rollback"}, 1)
	saved, err = os.ReadFile(f.api.server.path)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	f.api.post(restore, http.StatusUnprocessableEntity, nil)
	if after, err := os.ReadFile(f.api.server.path); err != nil || !bytes.Equal(saved, after) {
		t.Fatal("failed runtime apply failed to restore the exact prior YAML")
	}
	f.requireFiles(forkFile, oldFile, oldFile)
}

func TestAssetReplacementLivePermanentImage(t *testing.T) {
	f := newLiveAssetFixture(t)
	const oldFile, newFile = "old.png", "new.png"
	f.picture(oldFile, color.RGBA{R: 255, A: 255})
	f.picture(newFile, color.RGBA{B: 255, A: 255})
	f.addRoute(config.Filter{ID: "image", Layers: []config.FilterLayer{{Type: "image", File: oldFile}, {Type: "mask", Width: 24, Height: 24}}})
	f.start()
	reader := startMotionReader(t, f.port, "image")
	waitAssetLive(t, "initial overlay did not emit enough frames", 5*time.Second, func() bool { return reader.count() >= 12 })
	f.save(f.api.preview(assetReplacementRequest{Revision: f.revision(), File: oldFile, Replacement: newFile, Mode: "all"}, 1))
	publishedAt := time.Now()
	f.requireFiles(newFile)
	baseline := reader.count()
	waitAssetLive(t, "new overlay did not emit enough frames", 5*time.Second, func() bool { return reader.count() >= baseline+16 })
	assertAssetPixels(t, "permanent image", reader, publishedAt, true)
	if active := f.api.server.gateway.ActiveAssetFiles(); !slices.Equal(active, []string{newFile}) {
		t.Fatalf("permanent image retained unexpected assets %v", active)
	}
	f.requireRetired(reader)
}

func decodeAssetRTSP(t *testing.T, route string, reader *motionReader) ([]motionPacket, []byte) {
	t.Helper()
	reader.mu.Lock()
	video, audio := slices.Clone(reader.video), slices.Clone(reader.audio)
	reader.mu.Unlock()
	if len(video) < 20 || len(audio) < 60 {
		t.Fatalf("%s captured %d video and %d audio access units", route, len(video), len(audio))
	}

	var encoded bytes.Buffer
	var wallGap time.Duration
	var rtpGap int64
	for i, packet := range video {
		if i > 0 {
			previous := video[i-1]
			if packet.ssrc != previous.ssrc || packet.pts <= previous.pts {
				t.Fatalf("%s changed video session or reversed PTS at access unit %d", route, i)
			}
			wallGap = max(wallGap, packet.at.Sub(previous.at))
			rtpGap = max(rtpGap, packet.pts-previous.pts)
		}
		encoded.Write(packet.bytes)
	}
	g711 := bytes.Repeat([]byte{0xd5}, 160)
	var audioGap int64
	for i, packet := range audio {
		if !bytes.Equal(packet.bytes, g711) {
			t.Fatalf("%s changed the G.711 A-law payload", route)
		}
		if i > 0 {
			previous := audio[i-1]
			if packet.ssrc != previous.ssrc || packet.pts <= previous.pts {
				t.Fatalf("%s changed audio session or reversed PTS at access unit %d", route, i)
			}
			audioGap = max(audioGap, packet.pts-previous.pts)
		}
	}
	var skew int64
	var matched, pos int
	for _, packet := range video {
		for pos+1 < len(audio) && audio[pos+1].pts*90000/8000 <= packet.pts {
			pos++
		}
		if pos+1 < len(audio) {
			low, high := audio[pos].pts*90000/8000, audio[pos+1].pts*90000/8000
			if low <= packet.pts && packet.pts < high {
				matched++
				skew = max(skew, min(packet.pts-low, high-packet.pts))
			}
		}
	}
	videoGap := time.Duration(rtpGap) * time.Second / 90000
	audioDuration := time.Duration(audioGap) * time.Second / 8000
	avSkew := time.Duration(skew) * time.Second / 90000
	// Both overlay changes and rule activations can wait for the camera's
	// next IDR (one-second GOP). Camera audio resumes on the same timeline.
	if wallGap > 1500*time.Millisecond || videoGap > 1200*time.Millisecond || audioDuration > 1200*time.Millisecond || avSkew > 250*time.Millisecond || matched < len(video)*3/4 {
		t.Fatalf("%s continuity wall=%v PTS=%v audio=%v nearest A/V=%v matched=%d/%d", route, wallGap, videoGap, audioDuration, avSkew, matched, len(video))
	}

	decode := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-xerror", "-threads", "1", "-f", "h264", "-i", "pipe:0",
		"-vsync", "0", "-pix_fmt", "rgb24", "-threads", "1", "-f", "rawvideo", "pipe:1")
	decode.Stdin = &encoded
	pixels, err := decode.Output()
	const frameBytes = assetLiveWidth * assetLiveHeight * 3
	if err != nil || len(pixels) != len(video)*frameBytes {
		t.Fatalf("%s decoded %d pictures out of %d received: %v", route, len(pixels)/frameBytes, len(video), err)
	}
	t.Logf("%s decoded %d frames, %d G.711 A-law packets, max video gap wall=%v PTS=%v, max audio gap=%v, nearest A/V delta=%v, matched=%d", route, len(video), len(audio), wallGap, videoGap, audioDuration, avSkew, matched)
	return video, pixels
}

func assertAssetPixels(t *testing.T, route string, reader *motionReader, appliedAt time.Time, permanentImage bool) {
	t.Helper()
	video, pixels := decodeAssetRTSP(t, route, reader)
	const frameBytes = assetLiveWidth * assetLiveHeight * 3
	const old, next, camera = "old", "new", "camera"
	counts, changes := make(map[string]int), make(map[string]int)
	var lastPhase string
	var lastPixels []byte
	var oldAfterApply, recovered int
	for i, packet := range video {
		frame := pixels[i*frameBytes : (i+1)*frameBytes]
		probe := frame[(48*assetLiveWidth+56)*3:]
		r, g, b := probe[0], probe[1], probe[2]
		phase := ""
		switch {
		case r > 175 && g < 95 && b < 95:
			phase = old
		case b > 167 && r < 95 && g < 130:
			phase = next
		case !permanentImage && r > 170 && g > 170 && b > 170:
			phase = camera
		default:
			t.Fatalf("%s frame %d: unexpected RGB phase (%d,%d,%d)", route, i, r, g, b)
		}
		if phase != camera {
			for y := range 16 {
				for x := range 16 {
					p := frame[((y+4)*assetLiveWidth+x+4)*3:]
					if max(p[0], p[1], p[2]) > 24 {
						t.Fatalf("%s exposed protected pixels in frame %d while showing %s", route, i, phase)
					}
				}
			}
		}
		counts[phase]++
		if phase == lastPhase && !bytes.Equal(lastPixels, frame[90*assetLiveWidth*3:]) {
			changes[phase]++
		}
		if phase == old && counts[next] > 0 {
			t.Fatalf("%s reverted to the old asset within the decoded run", route)
		}
		if !packet.at.Before(appliedAt) {
			if phase == old {
				oldAfterApply++
			}
			if phase == camera && oldAfterApply > 0 && counts[next] == 0 {
				recovered++
			}
		}
		lastPhase, lastPixels = phase, frame[90*assetLiveWidth*3:]
	}
	for _, phase := range []string{old, next} {
		if counts[phase] < 8 || changes[phase] < 5 {
			t.Fatalf("%s did not continuously decode %s pixels: phases %v, changes %v", route, phase, counts, changes)
		}
	}
	if !permanentImage && (oldAfterApply < 6 || recovered < 7) {
		t.Fatalf("%s did not hold the old clip through EOF and recover: old after apply=%d, restored camera=%d", route, oldAfterApply, recovered)
	}
	t.Logf("%s decoded phases %v, changing frames %v, %d old frames after apply, %d camera frames between clips", route, counts, changes, oldAfterApply, recovered)
}
