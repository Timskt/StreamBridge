//go:build !lite && !liteweb

package editor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/assets"
	"streambridge/internal/config"
)

func TestVirtualSourceDocumentPreservesAssetAndSecretReference(t *testing.T) {
	const username, password = "${SB_TEST_CHANNEL_USER}", "${SB_TEST_CHANNEL_PASSWORD}"
	t.Setenv("SB_TEST_CHANNEL_USER", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_PASSWORD", rand.Text())
	cfg := config.Config{Sources: []config.Source{{ID: "lobby", VirtualSource: &config.VirtualSource{File: "loop.mp4", Audio: "g711a"},
		RTSPOutputs: []config.RTSPOutput{{Path: "/lobby", Username: username, Password: password}}}}}
	visible, err := json.Marshal(mask(cfg, "local-version"))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{os.Getenv("SB_TEST_CHANNEL_USER"), os.Getenv("SB_TEST_CHANNEL_PASSWORD")} {
		if strings.Contains(string(visible), secret) {
			t.Fatal("configuration document exposed a secret field")
		}
	}
	var doc document
	if err := json.Unmarshal(visible, &doc); err != nil {
		t.Fatal(err)
	}
	restored, err := doc.Config.restore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	template(&restored)
	source := restored.Sources[0]
	if source.URL != "" || source.VirtualSource.File != "loop.mp4" || source.VirtualSource.Audio != "g711a" ||
		source.RTSPOutputs[0].Username != username || source.RTSPOutputs[0].Password != password {
		t.Fatal("restore or export lost virtual source settings or changed RTSP secret references")
	}
}

func TestVirtualSourceMaterialVersionsAndBundle(t *testing.T) {
	const file = "loop.mp4"
	cfg := config.Config{Sources: []config.Source{
		{ID: "lobby", VirtualSource: &config.VirtualSource{File: file}},
		{ID: "signage", VirtualSource: &config.VirtualSource{File: file}},
	}}
	deps, err := bundleV2Dependencies(cfg, nil)
	if err != nil || !slices.Equal(deps, []string{file}) {
		t.Fatal("bundle did not collect and deduplicate channel material")
	}
	if _, err := bundleV2Dependencies(cfg, []assets.PortableMedia{{Name: "Loop.mp4"}}); err == nil {
		t.Fatal("case-insensitive collision accepted in bundle dependencies")
	}
	sets := map[string]*assetReferenceSet{file: {}}
	collectAssetReferences(sets, &cfg, "saved")
	collectAssetReferences(sets, &cfg, "running")
	if references := sets[file]; references.Count != 4 || references.Items[2].Stage != "running" || references.Items[2].Source != "lobby" {
		t.Fatal("asset catalog omitted a saved or running channel reference")
	}
	refs := replacementReferences(&cfg, "Loop.mp4")
	if len(refs) != 2 || refs[0].reference.Field != "file" || refs[0].reference.Kind != "virtual_source" {
		t.Fatal("case-insensitive references did not enumerate both channels")
	}
	old := testAssetVersion(file, 'a')
	next := testAssetVersion("next.mp4", 'b')
	replace := assetReplacementRequest{Mode: "selected", Selected: []int{0}}
	chosen, err := replace.choose(refs)
	if err != nil {
		t.Fatal(err)
	}
	video := assets.Metadata{Kind: "video"}
	if err := replace.switchVersion(&cfg, chosen, old, next, video); err != nil {
		t.Fatal(err)
	}
	if cfg.Sources[0].VirtualSource.File != next.File || cfg.Sources[1].VirtualSource.File != old.File || !cfg.AssetVersionPinned(old.File) {
		t.Fatal("selective version switch changed both channels or discarded the old material")
	}
	replace.Mode = "rollback"
	if err := replace.switchVersion(&cfg, replacementReferences(&cfg, next.File), next, old, video); err != nil {
		t.Fatal(err)
	}
	if cfg.Sources[0].VirtualSource.File != old.File || !cfg.AssetVersionPinned(next.File) {
		t.Fatal("channel version rollback did not preserve history")
	}
}

func TestVirtualSourceReplacementRejectsIncompatibleCopyAndShortClip(t *testing.T) {
	copySource := &config.VirtualSource{File: "old.mp4", VideoMode: "copy", Width: 320, Height: 180, FPS: 10}
	clipSource := &config.VirtualSource{Playlist: []config.VirtualItem{{File: "old.mp4", StartMS: 800, DurationMS: 1200,
		Crop: &config.VirtualCrop{X: 30, Y: 30, Width: 260, Height: 120}}}}
	cfg := config.Config{Sources: []config.Source{{ID: "direct", VirtualSource: copySource}, {ID: "playlist", VirtualSource: clipSource}}}
	input := assetReplacementRequest{Mode: "all"}
	refs := replacementReferences(&cfg, "old.mp4")
	old := testAssetVersion("old.mp4", 'a')
	next := testAssetVersion("new.mp4", 'b')
	meta := assets.Metadata{Kind: "video", Validated: true, VideoCodec: "h264", Width: 320, Height: 180, FPS: 10, VideoDurationSeconds: 3}
	for name, invalid := range map[string]assets.Metadata{
		"b frames":   {Kind: "video", Validated: true, VideoCodec: "h264", Width: 320, Height: 180, FPS: 10, VideoDurationSeconds: 3, HasBFrames: 2},
		"wrong size": {Kind: "video", Validated: true, VideoCodec: "h264", Width: 640, Height: 360, FPS: 10, VideoDurationSeconds: 3},
		"short clip": {Kind: "video", Validated: true, VideoCodec: "h264", Width: 320, Height: 180, FPS: 10, VideoDurationSeconds: 1},
	} {
		t.Run(name, func(t *testing.T) {
			if err := input.switchVersion(&cfg, refs, old, next, invalid); err == nil {
				t.Fatal("invalid candidate replaced selected files")
			}
			if copySource.File != old.File || clipSource.Playlist[0].File != old.File || len(cfg.AssetVersions) != 0 {
				t.Fatal("preflight failure mutated the document")
			}
		})
	}
	if err := input.switchVersion(&cfg, refs[1:], old, next, assets.Metadata{Kind: "video", Width: 288, Height: 180, VideoDurationSeconds: 3}); err == nil {
		t.Fatal("approved a replacement that could not cover the saved crop")
	}
	if clipSource.Playlist[0].File != old.File || len(cfg.AssetVersions) != 0 {
		t.Fatal("failed crop preflight changed the saved asset")
	}
	if err := input.switchVersion(&cfg, refs, old, next, meta); err != nil {
		t.Fatal(err)
	}
	if copySource.File != next.File || clipSource.Playlist[0].File != next.File || !cfg.AssetVersionPinned(old.File) {
		t.Fatal("compatible replacement did not update both channels or preserve the previous version")
	}
}

func TestVirtualSourceCropPreflightAndSave(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	const name = "local-tile.png"
	writeAssetTestImage(t, filepath.Join(dir, name))
	web := testEditor(t)
	cfg := historyLocalConfig(t)
	cfg.Sources[0].URL = ""
	cfg.Sources[0].VirtualSource = &config.VirtualSource{Playlist: []config.VirtualItem{{File: name, DurationMS: 1000}}}
	original := historyYAML(t, cfg)
	if err := os.WriteFile(web.path, original, 0600); err != nil {
		t.Fatal(err)
	}
	doc := mask(cfg, web.revision(original))
	entry := &doc.Config.Sources[0].VirtualSource.Playlist[0]
	entry.Crop = &config.VirtualCrop{X: 9, Y: 2, Width: 24, Height: 20}
	post := func(path string, code int) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		web.ServeHTTP(response, localRequest(web, path, body))
		if response.Code != code {
			t.Fatalf("%s: HTTP %d, expected %d: %s", path, response.Code, code, response.Body)
		}
		return response
	}
	for _, path := range []string{"/api/save", "/api/trial"} {
		if path == "/api/trial" {
			if err := app.CheckFeatures(new(cfg.WithDefaults())); err != nil {
				t.Log("FFmpeg unavailable, trial requires the virtual channel encoder")
				continue
			}
		}
		if response := post(path, http.StatusUnprocessableEntity); !strings.Contains(response.Body.String(), "裁剪区域超出素材画面") {
			t.Fatal("preflight did not identify the invalid crop")
		}
		if raw, err := os.ReadFile(web.path); err != nil || !bytes.Equal(raw, original) {
			t.Fatal("failed crop preflight changed the configuration")
		}
	}
	entry.Crop.X = 8
	post("/api/save", http.StatusOK)
	saved, _, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	if crop := saved.Sources[0].VirtualSource.Playlist[0].Crop; crop == nil || *crop != *entry.Crop {
		t.Fatal("saved YAML did not preserve the exact crop")
	}
}

func TestFileProgramLayerCanvasPreflight(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("FFmpeg unavailable")
	}
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	writeAssetTestImage(t, filepath.Join(dir, "item.png"))
	web := testEditor(t)
	cfg := historyLocalConfig(t)
	cfg.Sources[0].URL = ""
	cfg.Sources[0].VirtualSource = &config.VirtualSource{Width: 160, Height: 96, FPS: 10,
		Playlist: []config.VirtualItem{{File: "item.png", DurationMS: 1000, Filter: "cover"}}}
	cfg.Filters = []config.Filter{{ID: "cover", Layers: []config.FilterLayer{{Type: "mask", X: 140, Width: 20, Height: 32}}}}
	original := historyYAML(t, cfg)
	if err := os.WriteFile(web.path, original, 0600); err != nil {
		t.Fatal(err)
	}
	doc := mask(cfg, web.revision(original))
	post := func(path string, want int) {
		t.Helper()
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		web.ServeHTTP(response, localRequest(web, path, body))
		if response.Code != want {
			t.Fatalf("%s HTTP %d, expected %d: %s", path, response.Code, want, response.Body)
		}
	}
	post("/api/trial", http.StatusOK)
	doc.Config.Filters[0].Layers[0].X++
	post("/api/trial", http.StatusUnprocessableEntity)
	web.gateway = new(app.Gateway)
	doc.CheckRuntime = true
	post("/api/save", http.StatusUnprocessableEntity)
	if raw, err := os.ReadFile(web.path); err != nil || !bytes.Equal(raw, original) {
		t.Fatal("out-of-canvas mask changed the configuration")
	}
}

func TestVirtualSourceProgramReferencesIncludingDisabledItems(t *testing.T) {
	const still, poster, video, backup = "disabled.png", "ending.png", "first.mp4", "standby.png"
	channel := &config.VirtualSource{EndAction: "image", EndFile: poster, BackupFile: backup, Playlist: []config.VirtualItem{
		{File: video, DurationMS: 1000}, {Source: "camera", DurationMS: 1800}, {File: still, DurationMS: 1500, Disabled: true}, {File: video, StartMS: 400, DurationMS: 1000},
	}}
	cfg := config.Config{Sources: []config.Source{{ID: "news", VirtualSource: channel}}}
	deps, err := bundleV2Dependencies(cfg, []assets.PortableMedia{{Name: video}})
	if err != nil || !slices.Equal(deps, []string{still, poster, backup}) {
		t.Fatal("portable solution omitted the end card or a disabled program entry")
	}
	web := testEditor(t)
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	if err := os.WriteFile(web.path, historyYAML(t, cfg), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{still, poster, video, backup} {
		response := httptest.NewRecorder()
		web.ServeHTTP(response, assetRequest(web, "/api/assets/delete?file="+name, http.MethodPost, nil))
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "asset_in_use") {
			t.Errorf("saved program asset %q was not protected against deletion: HTTP %d", name, response.Code)
		}
	}
	refs := replacementReferences(&cfg, video)
	if len(refs) != 2 || refs[0].reference.Field != "playlist" || refs[1].reference.ItemIndex != 3 {
		t.Fatal("repeated clip does not have independent, addressable playlist references")
	}
	input := assetReplacementRequest{Mode: "selected", Selected: []int{1}}
	chosen, err := input.choose(refs)
	if err != nil {
		t.Fatal(err)
	}
	if err := input.switchVersion(&cfg, chosen, testAssetVersion(video, 'a'), testAssetVersion("new.mp4", 'b'), assets.Metadata{Kind: "video", VideoDurationSeconds: 2}); err != nil {
		t.Fatal(err)
	}
	if channel.Playlist[0].File != video || channel.Playlist[1].Source != "camera" || channel.Playlist[3].File != "new.mp4" || channel.Playlist[3].StartMS != 400 {
		t.Fatal("selective replacement changed another item or its timing")
	}
}

func TestVirtualSourceBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_VIRTUAL_SOURCE_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_VIRTUAL_SOURCE_BROWSER=1 to run Chromium integration")
	}
	for _, binary := range []string{"node", "ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Fatalf("%s is required for the opt-in browser integration", binary)
		}
	}
	t.Run("channels", testVirtualSourceBrowserChannels)
	t.Run("clip", testVirtualSourceBrowserClip)
	t.Run("rate", testVirtualSourceBrowserRate)
	t.Run("rate_navigation", testVirtualSourceBrowserRateNavigation)
	t.Run("file_program_filter", testVirtualSourceBrowserFileProgramFilter)
	t.Run("program_condition", testVirtualSourceBrowserProgramCondition)
	t.Run("trial_clock", testVirtualSourceBrowserTrialClock)
	t.Run("wizard", testVirtualSourceBrowserWizard)
	t.Run("batch_rtsp", func(t *testing.T) { testVirtualSourceBrowserRTSPWizard(t, "batch_rtsp") })
	t.Run("wizard_outputs", testVirtualSourceBrowserWizardOutputs)
	t.Run("wizard_restart", testVirtualSourceBrowserWizardRestart)
	t.Run("copy_audio", testVirtualSourceBrowserCopyAudio)
	t.Run("signals_and_live_program", testVirtualSourceBrowserLiveProgram)
	t.Run("lease", testVirtualSourceBrowserLease)
}

func testVirtualSourceBrowserTrialClock(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	video := filepath.Join(dir, "programme.mp4")
	encodeBrowserAsset(t, video, assetLivePattern("blue", 9))
	local := config.Config{
		Sources: []config.Source{{ID: "lineup", IdleTimeoutSecs: 1,
			RTSPOutputs: []config.RTSPOutput{{Path: "lineup", Username: rand.Text(), Password: rand.Text()}},
			History:     config.HistoryConfig{Enabled: true, Seconds: 5, MaxMiB: 4, MaxFrames: 120},
			VirtualSource: &config.VirtualSource{Clock: "resume", Width: assetLiveWidth, Height: assetLiveHeight, FPS: 10, BitrateKbps: 500,
				Playlist: []config.VirtualItem{{File: filepath.Base(video), Filter: "permanent", RateLimit: &config.VirtualRateLimit{Starts: 1, WindowSeconds: 60}}}}}},
		Filters: []config.Filter{
			// The colour probe is at (160,43), in the middle of the top stroke.
			{ID: "effect", Layers: []config.FilterLayer{{Type: "box", X: 110, Y: 30, Width: 100, Height: 56, Size: 24, Color: "#20ff20"}}},
			{ID: "permanent", Layers: []config.FilterLayer{{Type: "mask", Width: 68, Height: 48}}},
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	web := testEditor(t)
	_, done := startAssetBrowserGateway(t, ctx, web, local)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			} else if !t.Failed() {
				raw, err := os.ReadFile(config.AppearanceCheckpointPaths(web.path)[3])
				if err != nil || !bytes.Contains(raw, []byte("resume_ns")) || bytes.Contains(raw, []byte("lineup")) {
					t.Error("missing or non-private program checkpoint after browser playback")
				}
			}
		case <-time.After(6 * time.Second):
			t.Error("isolated preview gateway did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, "trial_clock", video, video)
}

func testVirtualSourceBrowserProgramCondition(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	t.Setenv("SB_TEST_CHANNEL_USER", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_PASSWORD", rand.Text())
	video := filepath.Join(dir, "program-motion.mp4")
	encodeBrowserAsset(t, video, assetLivePattern("blue", 4))
	const poster = "backup.jpg"
	picture := image.NewGray(image.Rect(0, 0, 160, 90))
	for i := range picture.Pix {
		picture.Pix[i] = 255
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, picture, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, poster), encoded.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	local := config.Config{Sources: []config.Source{{ID: "lineup", IdleTimeoutSecs: 1,
		RTSPOutputs: []config.RTSPOutput{{Path: "lineup", Username: rand.Text(), Password: rand.Text()}},
		VirtualSource: &config.VirtualSource{Width: assetLiveWidth, Height: assetLiveHeight, FPS: 10, BitrateKbps: 500,
			BackupFile: poster, Playlist: []config.VirtualItem{{File: filepath.Base(video)}}}}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	web := testEditor(t)
	_, done := startAssetBrowserGateway(t, ctx, web, local)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(6 * time.Second):
			t.Error("program condition gateway did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, "program_condition", video, filepath.Join(dir, poster))
	saved, _, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Sources) != 1 || len(saved.Sources[0].RTSPOutputs) != 1 || saved.Sources[0].RTSPOutputs[0] != local.Sources[0].RTSPOutputs[0] {
		t.Fatal("independent channel creation/removal changed the original output")
	}
	condition := saved.Sources[0].VirtualSource.Playlist[0].Condition
	if condition == nil || len(condition.All) != 2 || condition.All[0].Key != "business:visitors" ||
		condition.All[1].Not == nil || condition.All[1].Not.Key != "web:state" {
		t.Fatal("program condition did not round trip through YAML")
	}
}

func testVirtualSourceBrowserFileProgramFilter(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	video := filepath.Join(dir, "program-motion.mp4")
	encodeBrowserAsset(t, video, assetLivePattern("blue", 4))
	local := config.Config{
		Sources: []config.Source{{ID: "lineup", IdleTimeoutSecs: 1,
			RTSPOutputs: []config.RTSPOutput{{Path: "lineup", Username: rand.Text(), Password: rand.Text()}},
			VirtualSource: &config.VirtualSource{Width: assetLiveWidth, Height: assetLiveHeight, FPS: 10, BitrateKbps: 500,
				Playlist: []config.VirtualItem{{File: filepath.Base(video)}}}}},
		Filters: []config.Filter{
			{ID: "program-protected", Layers: []config.FilterLayer{
				{Type: "mask", Width: 74, Height: 64},
				{Type: "text", Text: "{{program.title}}", X: 92, Y: 12, Size: 24},
			}},
			{ID: "program-revised", Layers: []config.FilterLayer{
				{Type: "mask", X: assetLiveWidth - 65, Width: 65, Height: 64},
				{Type: "text", Text: "{{program.title}}", X: 92, Y: 12, Size: 24},
			}},
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	web := testEditor(t)
	_, done := startAssetBrowserGateway(t, ctx, web, local)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("file program gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("file program gateway did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, "file_program_filter", video, video)
	saved, _, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	item := saved.Sources[0].VirtualSource.Playlist[0]
	if item.Filter != "program-protected" || len(item.Variables) != 1 || item.Variables["title"] != "STREAMBRIDGE 17" {
		t.Fatal("the file program filter and variables did not round trip through YAML")
	}
}

func testVirtualSourceBrowserClip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	video := filepath.Join(dir, "editable-clip.mp4")
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", assetLivePattern("blue", 4),
		"-f", "lavfi", "-i", "sine=frequency=700:sample_rate=8000:duration=5", "-c:a", "aac", "-c:v", "libx264", "-threads", "1", "-g", "5", "-bf", "2", video)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("encode browser clip with a longer audio track: %v (%s)", err, output)
	}
	const poster = "edit-poster.jpg"
	picture := image.NewGray(image.Rect(0, 0, 96, 48))
	for y := range 48 {
		for x := 52; x < 96; x++ {
			picture.SetGray(x, y, color.Gray{Y: 220})
		}
	}
	var encoded bytes.Buffer
	if err := jpeg.Encode(&encoded, picture, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	// EXIF orientation 6 requests 90° rotation of a landscape picture.
	const exif = "\xff\xe1\x00\x22Exif\x00\x00MM\x00\x2a\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06\x00\x00\x00\x00\x00\x00"
	if err := os.WriteFile(filepath.Join(dir, poster), append([]byte("\xff\xd8"+exif), encoded.Bytes()[2:]...), 0600); err != nil {
		t.Fatal(err)
	}
	posterCrop := config.VirtualCrop{X: 55, Y: 11, Width: 40, Height: 24}
	local := config.Config{
		Sources: []config.Source{
			{ID: "lineup", OnDemand: true, RTSPOutputs: []config.RTSPOutput{{Path: "lineup", Username: rand.Text(), Password: rand.Text()}},
				VirtualSource: &config.VirtualSource{Playlist: []config.VirtualItem{
					{File: filepath.Base(video), StartMS: 200, DurationMS: 2600, SpeedPct: 150},
					{File: poster, DurationMS: 1000, Crop: &posterCrop},
					{Source: "camera", Filter: "safety", DurationMS: 1000},
				}}},
			{ID: "camera", URL: "rtsp://127.0.0.1:1/local-fixture", OnDemand: true,
				RTSPOutputs: []config.RTSPOutput{{Path: "camera", Filter: "safety", Username: rand.Text(), Password: rand.Text()}}},
		},
		Filters: []config.Filter{
			{ID: "safety", Layers: []config.FilterLayer{{Type: "mask", X: 8, Y: 8, Width: 52, Height: 52}}},
			{ID: "safety-plus", Layers: []config.FilterLayer{{Type: "mask", X: 12, Y: 8, Width: 62, Height: 52}}},
			{ID: "plain", Layers: []config.FilterLayer{{Type: "clock"}}},
		},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	web := testEditor(t)
	gateway, done := startAssetBrowserGateway(t, ctx, web, local)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("clip gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("clip gateway did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, "clip", video, filepath.Join(dir, poster))
	saved, _, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	items := saved.Sources[0].VirtualSource.Playlist
	if items[0].StartMS != 700 || items[0].DurationMS != 1400 || items[0].SpeedPct != 150 ||
		items[1].File != poster || items[1].DurationMS != 1000 || items[2].Filter != "safety-plus" {
		t.Fatal("the clip markers or protected source filter did not round trip through YAML")
	}
	if crop := items[0].Crop; crop == nil || *crop != (config.VirtualCrop{X: 9, Y: 7, Width: 80, Height: 52}) ||
		items[1].Crop == nil || *items[1].Crop != posterCrop || items[2].Crop != nil {
		t.Fatal("the two file crop selections did not round trip independently")
	}
	if rate := items[0].RateLimit; rate == nil || *rate != (config.VirtualRateLimit{Starts: 2, WindowSeconds: 45}) ||
		items[1].RateLimit != nil || items[2].RateLimit != nil {
		t.Fatal("the playback frequency limit did not round trip independently")
	}
	state, runtime := gateway.ProgramStatus("lineup")
	if state != "idle" || runtime == nil || runtime.EncoderStarts != 0 || runtime.EncoderPID != 0 {
		t.Fatal("editing and auditioning the local asset activated the program encoder")
	}
}

func testVirtualSourceBrowserWizard(t *testing.T) {
	testVirtualSourceBrowserRTSPWizard(t, "wizard")
}

func testVirtualSourceBrowserRTSPWizard(t *testing.T, phase string) {
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	t.Setenv("SB_TEST_CHANNEL_USER", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_PASSWORD", rand.Text())
	fixture := liveAssetFixture{api: replacementAPI{t: t}, dir: t.TempDir()}
	video := filepath.Join(fixture.dir, "wizard-motion.mp4")
	encodeBrowserAsset(t, video, assetLivePattern("blue", 6))
	poster := video
	initial := config.Config{}
	if phase == "batch_rtsp" {
		t.Setenv("SB_TEST_CHANNEL_USER_2", rand.Text())
		t.Setenv("SB_TEST_CHANNEL_PASSWORD_2", rand.Text())
		fixture.picture("wizard-poster.png", color.RGBA{G: 150, A: 255})
		poster = filepath.Join(fixture.dir, "wizard-poster.png")
		initial.Filters = []config.Filter{{ID: "quiet", Mute: true}}
	}
	web, err := ListenWithReadOnlyCodeAt(filepath.Join(t.TempDir(), "gateway.yaml"), "127.0.0.1:0", "sbw-"+rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = web.Close() })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, done := startAssetBrowserGateway(t, ctx, web, initial)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("wizard gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("wizard gateway did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, phase, video, poster)
	local, _, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(local.Sources) != 1 || local.Sources[0].ID != "wizard" || local.Sources[0].VirtualSource == nil ||
		local.Sources[0].VirtualSource.File != filepath.Base(video) || local.Sources[0].URL != "" {
		t.Fatal("the wizard did not persist a pure RTSP file channel")
	}
	outputs := local.Sources[0].RTSPOutputs
	if len(outputs) != 2 || !outputs[0].Disabled || outputs[1].Disabled {
		t.Fatal("the two authenticated outputs did not retain independent enable states")
	}
	for index, output := range outputs {
		suffix := ""
		if phase == "batch_rtsp" && index == 1 {
			suffix = "_2"
		}
		if output.Username != "${SB_TEST_CHANNEL_USER"+suffix+"}" || output.Password != "${SB_TEST_CHANNEL_PASSWORD"+suffix+"}" {
			t.Fatal("the wizard did not retain environment references")
		}
	}
}

func testVirtualSourceBrowserWizardOutputs(t *testing.T) {
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	t.Setenv("SB_TEST_CHANNEL_USER", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_PASSWORD", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_SRT", "srt://127.0.0.1:19881?passphrase="+rand.Text())
	t.Setenv("SB_TEST_CHANNEL_WHIP", "https://127.0.0.1:19882/whip?token="+rand.Text())
	const publish = "rtsp://127.0.0.1:19883/record"
	web := testEditor(t)
	initial := config.Config{Filters: []config.Filter{{ID: "quiet", Mute: true}}, Branding: config.Branding{Accent: "#126269"}}
	if err := os.WriteFile(web.path, historyYAML(t, initial), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- web.Run(ctx, nil) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("standalone wizard shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("standalone wizard did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, "wizard_outputs", "", "")
	local, _, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(local.Sources) != 2 || local.SIP.AdvertisedIP != "127.0.0.1" || local.RTSPListen != "127.0.0.1:19854" {
		t.Fatal("wizard did not persist the shared listeners and independent channels")
	}
	channel, publishOnly := local.Sources[0], local.Sources[1]
	if channel.ID != "mixed-output" || channel.VirtualSource == nil || channel.VirtualSource.Audio != "g711a" ||
		len(channel.Targets) != 2 || len(channel.RTSPOutputs) != 2 || len(channel.SRTOutputs) != 1 || len(channel.WHIPOutputs) != 1 {
		t.Fatal("wizard did not persist all output types")
	}
	gb1, gb2 := channel.Targets[0], channel.Targets[1]
	if gb1.Disabled || !gb2.Disabled || gb1.Username != "${SB_TEST_CHANNEL_USER}" || gb1.Password != "${SB_TEST_CHANNEL_PASSWORD}" ||
		gb1.Schedule == nil || gb1.Schedule.Start != "09:30" || gb2.DeviceID != "device-2" || gb2.RegistrationID != "register-2" {
		t.Fatal("wizard did not persist GB authentication references, identities, schedule and enable states")
	}
	if channel.RTSPOutputs[0].Path != "/live/mixed-output" || channel.RTSPOutputs[1].PublishURL != publish ||
		channel.SRTOutputs[0].URL != "${SB_TEST_CHANNEL_SRT}" || channel.WHIPOutputs[0].URL != "${SB_TEST_CHANNEL_WHIP}" || channel.WHIPOutputs[0].Filter != "quiet" {
		t.Fatal("wizard did not preserve RTSP destinations, SRT/WHIP template references or the output filter")
	}
	if publishOnly.ID != "publish-only" || len(publishOnly.RTSPOutputs) != 1 || publishOnly.RTSPOutputs[0].Path != "" ||
		publishOnly.RTSPOutputs[0].PublishURL == "" || len(publishOnly.Targets)+len(publishOnly.SRTOutputs)+len(publishOnly.WHIPOutputs) != 0 {
		t.Fatal("standalone active RTSP publisher unexpectedly requires a pull path or additional output")
	}
}

func testVirtualSourceBrowserWizardRestart(t *testing.T) {
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	t.Setenv("SB_TEST_CHANNEL_USER", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_PASSWORD", rand.Text())
	configPath := filepath.Join(t.TempDir(), "gateway.yaml")
	if err := os.WriteFile(configPath, historyYAML(t, config.Config{}), 0600); err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"wizard_restart_before", "wizard_restart_after"} {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		web, err := ListenWithAddress(configPath, "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer web.Close()
		cfg, err := config.Load(configPath)
		if err != nil {
			t.Fatal(err)
		}
		if phase == "wizard_restart_after" && cfg.RTSPListen != "127.0.0.1:8554" {
			t.Fatal("the first active local path did not establish the default loopback listener")
		}
		ready, done := make(chan struct{}), make(chan error, 1)
		go func() {
			done <- app.RunWithOptions(ctx, cfg, "channel-wizard-restart-test", app.Options{Serve: func(ctx context.Context, gateway *app.Gateway) error {
				close(ready)
				return web.Run(ctx, gateway)
			}})
		}()
		select {
		case <-ready:
		case err := <-done:
			if phase == "wizard_restart_after" && (errors.Is(err, syscall.EADDRINUSE) || errors.Is(err, syscall.Errno(10048))) {
				t.Skip("default loopback RTSP port is occupied")
			}
			t.Fatalf("start gateway: %v", err)
		case <-time.After(6 * time.Second):
			t.Fatal("gateway did not start")
		}
		runVirtualSourceBrowser(t, ctx, web, phase, "", "")
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("stop gateway: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("gateway did not stop")
		}
	}
}

func testVirtualSourceBrowserCopyAudio(t *testing.T) {
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	t.Setenv("SB_TEST_CHANNEL_USER", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_PASSWORD", rand.Text())
	fixture := liveAssetFixture{api: replacementAPI{t: t}, dir: t.TempDir()}
	video := filepath.Join(fixture.dir, "copy-audio.mp4")
	image := filepath.Join(fixture.dir, "poster.png")
	cmd := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", assetLivePattern("blue", 3),
		"-f", "lavfi", "-i", "sine=frequency=700:sample_rate=8000:duration=0.6", "-c:a", "aac", "-c:v", "libx264", "-threads", "1", "-g", "5", "-bf", "2", "-pix_fmt", "yuv420p", video)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("encode browser audio fixture: %v (%s)", err, output)
	}
	fixture.picture(filepath.Base(image), color.RGBA{R: 9, G: 190, B: 115, A: 255})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	web := testEditor(t)
	_, done := startAssetBrowserGateway(t, ctx, web, config.Config{})
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("copy audio gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("copy audio gateway did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, "copy_audio", video, image)
	local, _, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(local.Sources) != 1 || local.Sources[0].VirtualSource == nil {
		t.Fatal("Web did not persist the direct channel")
	}
	remux := local.Sources[0].VirtualSource
	if !strings.HasPrefix(remux.File, "live-v2-low_bandwidth-g711u-") || remux.VideoMode != "copy" || remux.VideoCodec != "h265" || remux.Audio != "g711u" ||
		remux.Width != 0 || remux.Height != 0 || remux.FPS != 0 || remux.BitrateKbps != 0 {
		t.Fatal("YAML lost direct playback settings or saved encoder overrides")
	}
}

func testVirtualSourceBrowserLease(t *testing.T) {
	t.Setenv("SB_TEST_CHANNEL_USER", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_PASSWORD", rand.Text())
	f := liveAssetFixture{api: replacementAPI{t, testEditor(t)}, dir: t.TempDir()}
	t.Setenv("STREAMBRIDGE_ASSETS", f.dir)
	const video, image = "lease-program.mp4", "lease-poster.png"
	f.clip(video, "blue")
	f.picture(image, color.RGBA{R: 9, G: 190, B: 115, A: 255})
	channel := config.Source{ID: "lineup", IdleTimeoutSecs: 1,
		VirtualSource: &config.VirtualSource{
			Width: assetLiveWidth, Height: assetLiveHeight, FPS: 10, Audio: "mute", BitrateKbps: 512,
			BackupFile: image,
			Playlist:   []config.VirtualItem{{File: video, Repeat: 12}, {File: image, DurationMS: 1200}},
		},
		RTSPOutputs: []config.RTSPOutput{{Path: "lineup", Username: "${SB_TEST_CHANNEL_USER}", Password: "${SB_TEST_CHANNEL_PASSWORD}"}},
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	web := f.api.server
	gateway, done := startAssetBrowserGateway(t, ctx, web, config.Config{Sources: []config.Source{channel}})
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("program lease gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("program lease gateway did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, "lease", filepath.Join(f.dir, video), filepath.Join(f.dir, image))
	waitAssetLive(t, "operator or encoder remained after both monitors closed", 5*time.Second, func() bool {
		state, program := gateway.ProgramStatus(channel.ID)
		return state == "idle" && program != nil && program.ControlLock == nil && program.EncoderPID == 0
	})
}

func testVirtualSourceBrowserRate(t *testing.T) {
	testBrowserRate(t, false)
}

func testVirtualSourceBrowserRateNavigation(t *testing.T) {
	testBrowserRate(t, true)
}

func testBrowserRate(t *testing.T, navigation bool) {
	t.Helper()
	f := liveAssetFixture{api: replacementAPI{t, testEditor(t)}, dir: t.TempDir()}
	t.Setenv("STREAMBRIDGE_ASSETS", f.dir)
	const video, still = "limited-program.mp4", "limited-backup.png"
	f.picture(still, color.RGBA{R: 9, G: 190, B: 115, A: 255})
	channel := config.Source{ID: "lineup", IdleTimeoutSecs: 1,
		RTSPOutputs: []config.RTSPOutput{{Path: "lineup", Username: rand.Text(), Password: rand.Text()}},
		VirtualSource: &config.VirtualSource{
			Width: assetLiveWidth, Height: assetLiveHeight, FPS: 10, Audio: "mute", BitrateKbps: 512,
			BackupFile: still,
			Playlist: []config.VirtualItem{{File: video, DurationMS: 2200,
				RateLimit: &config.VirtualRateLimit{Starts: 1, WindowSeconds: 7}}},
		},
	}
	phase := "rate"
	seconds := 3
	if navigation {
		phase = "rate_navigation"
		const other = "other-program.mp4"
		seconds = 8
		encodeBrowserAsset(t, filepath.Join(f.dir, other), assetLivePattern("white", 4))
		channel.VirtualSource.Playlist[0].DurationMS = 8000
		channel.VirtualSource.Playlist[0].RateLimit.WindowSeconds = 60
		channel.VirtualSource.Playlist = append(channel.VirtualSource.Playlist, config.VirtualItem{File: other})
		channel.VirtualSource.EndAction = "stop"
	}
	encodeBrowserAsset(t, filepath.Join(f.dir, video), assetLivePattern("blue", seconds))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	web := f.api.server
	gateway, done := startAssetBrowserGateway(t, ctx, web, config.Config{Sources: []config.Source{channel}})
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("program frequency gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("program frequency gateway did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, phase, filepath.Join(f.dir, video), filepath.Join(f.dir, still))
	state, program := gateway.ProgramStatus(channel.ID)
	if state != "idle" || program == nil || program.EncoderPID != 0 {
		t.Fatalf("playback frequency preview left a running encoder: %q %+v", state, program)
	}
}

func testVirtualSourceBrowserChannels(t *testing.T) {
	t.Setenv("STREAMBRIDGE_ASSETS", t.TempDir())
	t.Setenv("SB_TEST_CHANNEL_USER", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_PASSWORD", rand.Text())
	fixture := liveAssetFixture{api: replacementAPI{t: t}, dir: t.TempDir()}
	const videoName, imageName = "channel-test.mp4", "channel-poster.png"
	video := filepath.Join(fixture.dir, videoName)
	encodeBrowserAsset(t, video, assetLivePattern("blue", 6))
	copyFixture := exec.CommandContext(t.Context(), "ffmpeg", "-v", "error", "-filter_threads", "1", "-f", "lavfi", "-i", assetLivePattern("blue", 1),
		"-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=1", "-c:a", "aac", "-c:v", "libx264", "-threads", "1", "-g", "5", "-bf", "2", "-pix_fmt", "yuv420p", filepath.Join(fixture.dir, "channel-copy.mp4"))
	if output, err := copyFixture.CombinedOutput(); err != nil {
		t.Fatalf("encode browser copy fixture: %v (%s)", err, output)
	}
	fixture.picture(imageName, color.RGBA{R: 9, G: 190, B: 115, A: 255})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	standalone := testEditor(t)
	runBrowser := func(web *Server, phase string) {
		t.Helper()
		runVirtualSourceBrowser(t, ctx, web, phase, video, filepath.Join(fixture.dir, imageName))
	}
	standaloneDone := make(chan error, 1)
	go func() { standaloneDone <- standalone.Run(ctx, nil) }()
	defer func() {
		cancel()
		select {
		case err := <-standaloneDone:
			if err != nil {
				t.Errorf("standalone editor shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("standalone editor did not stop")
		}
	}()
	runBrowser(standalone, "authoring")
	local, _, err := standalone.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(local.Sources) != 4 || local.Sources[0].VirtualSource == nil || local.Sources[0].VirtualSource.File != videoName || local.Sources[0].URL != "" {
		t.Fatal("Web did not save a pure local video source")
	}
	if outputs := local.Sources[0].RTSPOutputs; len(outputs) != 1 || outputs[0].Username != "${SB_TEST_CHANNEL_USER}" || outputs[0].Password != "${SB_TEST_CHANNEL_PASSWORD}" {
		t.Fatal("Web did not retain the authenticated RTSP secret references")
	}
	if targets := local.Sources[0].Targets; len(targets) != 2 || targets[0].Disabled || !targets[1].Disabled {
		t.Fatal("the two GB targets did not retain their independent enable states")
	}
	shared, first, second := local.Sources[1], local.Sources[2], local.Sources[3]
	if shared.VirtualSource == nil || first.VirtualSource == nil || second.VirtualSource == nil ||
		shared.VirtualSource.VideoCodec != "h265" || first.VirtualSource.WithDefaults().VideoCodec != "h264" || second.VirtualSource.VideoCodec != "h265" {
		t.Fatal("batch default or individual video codec changed on YAML readback")
	}
	if shared.ID != "cast" || len(shared.Targets) != 2 || shared.Targets[0].Disabled || !shared.Targets[1].Disabled ||
		shared.Targets[1].DeviceID != "34020000001110000011" || shared.Targets[1].ChannelID != "34020000001320000011" ||
		shared.Targets[1].Name != "园区第二路" || shared.Targets[0].Schedule == nil || shared.Targets[1].Schedule == nil ||
		shared.Targets[0].Schedule.End != "06:00" || shared.Targets[1].Schedule.End != "05:00" || len(shared.Targets[1].Schedule.Days) != 6 {
		t.Fatal("shared batch lost the generated identities, independent enable or cross-midnight time window")
	}
	if first.ID != "own-01" || second.ID != "own-02" || len(first.Targets) != 1 || len(second.Targets) != 1 ||
		first.VirtualSource == nil || second.VirtualSource == nil || first.VirtualSource.StartMS != 100 || second.VirtualSource.StartMS != 500 ||
		first.VirtualSource.FPS != 10 || second.VirtualSource.FPS != 12 || second.VirtualSource.BitrateKbps != 260 ||
		second.Targets[0].DeviceID != "00000000000009007199221" || second.Targets[0].ChannelID != "00000000000009007199231" {
		t.Fatal("independent batch lost serial precision, start offset or per-source overrides")
	}
	for _, source := range local.Sources[1:] {
		for _, target := range source.Targets {
			if target.Username != "${SB_TEST_CHANNEL_USER}" || target.Password != "${SB_TEST_CHANNEL_PASSWORD}" {
				t.Fatal("batch did not retain authentication references")
			}
		}
	}
	// Only the pure RTSP variant enters the local gateway. Never send the
	// platform configurations from this UI test to a registrar.
	local.Sources = local.Sources[:1:1]
	local.Sources[0].Targets = nil
	web := testEditor(t)
	_, gatewayDone := startAssetBrowserGateway(t, ctx, web, local)
	defer func() {
		cancel()
		select {
		case err := <-gatewayDone:
			if err != nil {
				t.Errorf("live gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("live gateway did not stop within 6 seconds")
		}
	}()
	runBrowser(web, "runtime")
	reread, _, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(reread.Sources) != 4 || reread.Sources[0].VirtualSource.FPS != 12 || reread.Sources[2].VirtualSource == nil || reread.Sources[2].VirtualSource.File != imageName {
		t.Fatal("Web runtime changes did not round trip")
	}
	remux := reread.Sources[1].VirtualSource
	if remux == nil || !strings.HasPrefix(remux.File, "live-v1-eco-") || remux.VideoMode != "copy" || remux.Audio != "mute" || remux.Clock != "viewer" ||
		remux.Width != 0 || remux.Height != 0 || remux.FPS != 0 || remux.BitrateKbps != 0 || remux.VideoCodec == "h265" {
		t.Fatal("copy or viewer mode lost on reload, or encoder defaults were persisted into a remux channel")
	}
	program := reread.Sources[3].VirtualSource
	if program == nil || program.File != "" || len(program.Playlist) != 3 || program.Playlist[0].File != videoName || program.Playlist[0].StartMS != 200 ||
		program.Playlist[1].File != imageName || !program.Playlist[2].Disabled || program.EndFile != imageName || program.BackupFile != imageName || program.EndAction != "image" || program.Clock != "resume" || program.Fit != "cover" {
		t.Fatal("the mixed playlist, disabled entry or channel playback policy changed on reload")
	}
	clip, still := program.Playlist[0], program.Playlist[1]
	if program.Order != "weighted" || program.Seed != 27 || clip.Weight != 2 || clip.SpeedPct != 150 || clip.VolumePct == nil || *clip.VolumePct != 0 ||
		clip.Rotate != 90 || clip.Mirror != "horizontal" || still.Rotate != 180 || still.SpeedPct != 0 || still.VolumePct != nil ||
		still.FadeInMS != 400 || still.FadeOutMS != 400 {
		t.Fatal("weighted program, explicit mute or program transforms changed on disk")
	}
	scheduled := program.Playlist[2]
	if scheduled.ValidFrom != "2031-12-01T20:30:00.123456789+08:00" || scheduled.ValidUntil != "2031-12-18T00:00:00Z" ||
		scheduled.Schedule == nil || scheduled.Schedule.TimeZone != "Asia/Shanghai" || scheduled.Schedule.Start != "21:30" ||
		scheduled.Schedule.End != "02:15" || len(scheduled.Schedule.Days) != 6 || len(scheduled.Schedule.IncludeDates) != 1 ||
		scheduled.Schedule.IncludeDates[0] != "2031-12-07" || len(scheduled.Schedule.ExcludeDates) != 1 || scheduled.Schedule.ExcludeDates[0] != "2031-12-10" {
		t.Fatal("program availability bounds or calendar changed on disk")
	}
}

func runVirtualSourceBrowser(t *testing.T, ctx context.Context, web *Server, phase, video, image string) {
	t.Helper()
	timeout := 90 * time.Second
	if phase == "lease" && os.Getenv("STREAMBRIDGE_VIRTUAL_LEASE_REALTIME") == "1" {
		timeout += 100 * time.Second
	}
	processCtx, done := context.WithTimeout(ctx, timeout)
	defer done()
	command := exec.CommandContext(processCtx, "node", filepath.Join("..", "..", "scripts", "virtual-source-smoke.cjs"))
	command.Env = append(browserProcessEnv(), "STREAMBRIDGE_LIVE_URL="+web.Address(), "STREAMBRIDGE_LIVE_CODE="+web.code,
		"STREAMBRIDGE_TEST_PHASE="+phase, "STREAMBRIDGE_TEST_VIDEO="+video, "STREAMBRIDGE_TEST_IMAGE="+image,
		"STREAMBRIDGE_TEST_VIEWER_CODE="+web.readOnlyCode)
	output, err := command.CombinedOutput()
	message := strings.ReplaceAll(string(output), web.code, "[redacted]")
	if web.readOnlyCode != "" {
		message = strings.ReplaceAll(message, web.readOnlyCode, "[redacted]")
	}
	for _, name := range []string{"SB_TEST_CHANNEL_USER", "SB_TEST_CHANNEL_PASSWORD", "SB_TEST_CHANNEL_USER_2", "SB_TEST_CHANNEL_PASSWORD_2", "SB_TEST_CHANNEL_SRT", "SB_TEST_CHANNEL_WHIP"} {
		if value := os.Getenv(name); value != "" {
			message = strings.ReplaceAll(message, value, "[redacted]")
		}
	}
	if err != nil {
		t.Fatalf("%s browser flow: %v\n%s", phase, err, message)
	}
	t.Log(strings.TrimSpace(message))
}

func testVirtualSourceBrowserLiveProgram(t *testing.T) {
	t.Setenv("SB_TEST_CHANNEL_USER", rand.Text())
	t.Setenv("SB_TEST_CHANNEL_PASSWORD", rand.Text())
	f := newLiveAssetFixture(t)
	f.config.FilterMaxWorkers = 0 // Independent input and output filter stages.
	const video, image = "program-sequence.mp4", "program-poster.png"
	f.clip(video, "blue")
	f.picture(image, color.RGBA{R: 9, G: 190, B: 115, A: 255})
	f.addRoute(config.Filter{ID: "protected", Layers: []config.FilterLayer{{Type: "mask", X: 8, Y: 8, Width: 52, Height: 52}}})
	f.config.Filters = append(f.config.Filters, config.Filter{ID: "program-graphics",
		Layers: []config.FilterLayer{
			{Type: "text", Text: "condition", Appearance: &config.AppearanceRule{ID: "sensor-notice", Mode: "variable",
				Variable: &config.AppearanceCondition{Key: "business:threshold", Operator: "gt", Value: "9007199254740992"}}},
			{Type: "video", File: video, FullFrame: true, Appearance: &config.AppearanceRule{ID: "manual-video", Mode: "manual", Playback: "once"}},
			{Type: "image", File: image, X: 8, Y: 8, Width: 40, Height: 24},
			{Type: "clock", X: 12, Y: 100, Appearance: &config.AppearanceRule{ID: "weekday-clock", Mode: "interval", IntervalSeconds: 1800, DurationSeconds: 5,
				Calendar: &config.Schedule{TimeZone: "Asia/Shanghai", Start: "09:00", End: "18:00", Days: []string{"mon", "tue", "wed", "thu", "fri"}}}},
			{Type: "sharpen", Appearance: &config.AppearanceRule{ID: "live-sharpen", Mode: "live_duration", DurationSeconds: 5,
				LiveDuration: &config.AppearanceLiveDuration{AfterSeconds: 3600, Repeat: "interval", IntervalSeconds: 1800}}},
		},
		DirectorScenes: []config.DirectorScene{
			{ID: "closing", Name: "今日节目已结束", Audio: "camera", Priority: 10,
				Appearance: &config.AppearanceRule{ID: "closing-event", Mode: "event", Event: "closing", DurationSeconds: 45, PersistHistory: true},
				Layers:     []config.FilterLayer{{Type: "clock", X: 12, Y: 100}}},
			{ID: "notice", Name: "临时公告", Audio: "camera", Priority: 20,
				Appearance: &config.AppearanceRule{ID: "notice-event", Mode: "event", Event: "notice", DurationSeconds: 10},
				Layers:     []config.FilterLayer{{Type: "clock", X: 12, Y: 100}}},
		},
	})
	// These routes are passive. Only the mixed program should start the camera.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	web := f.api.server
	gateway, done := startAssetBrowserGateway(t, ctx, web, f.config)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("live program gateway shutdown: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("live program gateway did not stop")
		}
	}()
	runVirtualSourceBrowser(t, ctx, web, "signals", filepath.Join(f.dir, video), filepath.Join(f.dir, image))
	runVirtualSourceBrowser(t, ctx, web, "mixed", filepath.Join(f.dir, video), filepath.Join(f.dir, image))
	current, _, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	if len(current.Sources) != 5 {
		t.Fatalf("got %d sources, want one fake camera and four virtual sources", len(current.Sources))
	}
	for i, kind := range []string{"solid", "bars", "test"} {
		source := current.Sources[i+1].VirtualSource
		background := ""
		if kind == "solid" {
			background = "#a91d44"
		}
		if source == nil || source.Signal != kind || source.File != "" || len(source.Playlist) != 0 || source.Background != background {
			t.Fatalf("%s signal changed on YAML readback", kind)
		}
		if (source.WithDefaults().VideoCodec == "h265") != (kind == "test") {
			t.Fatalf("%s output codec changed on YAML readback", kind)
		}
	}
	program := current.Sources[4].VirtualSource
	if program == nil || len(program.Playlist) != 3 || program.Playlist[0].File != video || program.Playlist[1].Source != "studio" ||
		program.Playlist[1].Filter != "live-mask" || program.Playlist[1].DurationMS != 3200 || program.Playlist[2].File != image ||
		program.EndAction != "source" || program.EndSource != "studio" || program.EndFilter != "live-mask" {
		t.Fatal("mixed program or its source and filter references did not survive reload")
	}
	if outputs := current.Sources[4].RTSPOutputs; len(outputs) != 2 || outputs[0].Filter != "program-graphics" || outputs[1].Filter != "program-graphics" {
		t.Fatal("the two paths did not survive YAML readback with a shared filter")
	}
	for _, filter := range current.Filters {
		if filter.ID == "program-graphics" {
			rules := filter.AppearanceByID()
			if rules["live-sharpen"].LiveDuration.Restart != "resume" || !rules["live-sharpen"].PersistHistory || !rules["closing-event"].PersistHistory {
				t.Fatal("live duration and retention settings did not survive YAML readback")
			}
		}
	}
	if plays := f.camera.plays.Load(); plays != 2 {
		t.Fatalf("camera PLAY requests = %d, want one for each separated live interval", plays)
	}
	if err := f.camera.waitForNoSessions(12 * time.Second); err != nil {
		t.Fatal(err)
	}
	waitAssetLive(t, "mixed-program filter remained after stop", 8*time.Second, func() bool {
		for _, branch := range gateway.ProcessingStatus() {
			if branch.PID != 0 || branch.State != "idle" {
				return false
			}
		}
		return true
	})
}
