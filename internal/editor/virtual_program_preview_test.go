//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"image/jpeg"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"streambridge/internal/app"
	"streambridge/internal/config"
	"streambridge/internal/virtualsource"
)

const programCuePath = "/api/virtual-program-preview"
const programCueBody = `{"source":"program","item_index":1}`

func TestVirtualSourceProgramPreviewAccess(t *testing.T) {
	web := testEditor(t)
	web.readOnlyCode = rand.Text()
	accounts := []monitorAccount{
		{ID: "preview-viewer", Code: rand.Text(), Role: "viewer", Streams: []string{"camera/protected"}},
		{ID: "preview-observer", Code: rand.Text(), Role: "observer", Streams: []string{"camera/protected"}},
		{ID: "preview-integration", Code: rand.Text(), Role: "integration", Write: []string{"web:fixture"}},
	}
	encoded, err := json.Marshal(accounts)
	if err != nil || web.ConfigureAccounts(string(encoded)) != nil {
		t.Fatal("could not configure limited accounts")
	}
	for _, test := range []struct {
		name   string
		code   string
		origin string
		want   int
	}{
		{"anonymous", "", web.Address(), http.StatusUnauthorized},
		{"read-only", web.readOnlyCode, web.Address(), http.StatusForbidden},
		{"viewer", accounts[0].Code, web.Address(), http.StatusForbidden},
		{"observer", accounts[1].Code, web.Address(), http.StatusForbidden},
		{"integration", accounts[2].Code, web.Address(), http.StatusForbidden},
		{"cross-site", web.code, "https://other.example", http.StatusForbidden},
		{"no origin", web.code, "", http.StatusForbidden},
		{"standalone", web.code, web.Address(), http.StatusConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			for _, req := range []*http.Request{
				assetRequest(web, programCuePath, http.MethodPost, []byte(programCueBody)),
				assetRequest(web, "/api/virtual-program", http.MethodPost, []byte(`{"source":"program","action":"restart"}`)),
				assetRequest(web, "/api/virtual-program/status?source=program", http.MethodGet, nil),
			} {
				req.Header.Set("Origin", test.origin)
				req.Header.Del("Authorization")
				if test.code != "" {
					req.Header.Set("Authorization", "Bearer "+test.code)
				}
				want := test.want
				if req.Method == http.MethodGet && test.origin == "" {
					want = http.StatusConflict // Safe method, valid editor, no running gateway.
				}
				out := httptest.NewRecorder()
				web.ServeHTTP(out, req)
				if out.Code != want {
					t.Errorf("%s got HTTP %d, want %d", req.URL.Path, out.Code, want)
				}
			}
		})
	}
}

func TestVirtualSourceProgramPreviewEndsWhenProgramChanges(t *testing.T) {
	f := newLiveAssetFixture(t)
	f.config.FilterMaxWorkers = 0 // Both a protected input and a post-channel template.
	f.addRoute(config.Filter{ID: "protected", Layers: []config.FilterLayer{{Type: "mask", X: 8, Y: 8, Width: 52, Height: 52}}})
	f.config.Filters = append(f.config.Filters, config.Filter{ID: "program-mask", Layers: []config.FilterLayer{{Type: "mask", X: 20, Width: 18, Height: 18}}})
	f.config.Sources = append(f.config.Sources, config.Source{ID: "program", VirtualSource: &config.VirtualSource{
		Playlist: []config.VirtualItem{{Source: "camera", Filter: "protected", DurationMS: 4000}},
	}, RTSPOutputs: []config.RTSPOutput{{Path: "program", Username: "reader", Password: rand.Text(), Filter: "program-mask"}}})
	web := f.api.server
	ctx, cancel := context.WithTimeout(t.Context(), 22*time.Second)
	defer cancel()
	gateway, done := startAssetBrowserGateway(t, ctx, web, f.config)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("stop local gateway: %v", err)
			}
		case <-time.After(6 * time.Second):
			t.Error("local gateway did not stop within six seconds")
		}
	}()
	open := func(revision string) *http.Response {
		t.Helper()
		request := assetRequest(web, programCuePath, http.MethodPost, []byte(programCueBody))
		// Send an actual HTTP request so a playlist reload must terminate the
		// live multipart reader without help from the browser.
		request.RequestURI = ""
		request.Header.Set("X-Config-Revision", revision)
		response, err := http.DefaultClient.Do(request.WithContext(ctx))
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	current, revision, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		edit func(*config.Config)
	}{
		{"input mask", func(cfg *config.Config) { cfg.Filters[0].Layers[0].X += 2 }},
		{"output mask", func(cfg *config.Config) { cfg.Filters[1].Layers[0].X += 2 }},
		{"output path", func(cfg *config.Config) { cfg.Sources[1].RTSPOutputs[0].Path = "alternate" }},
		{"input reference", func(cfg *config.Config) { cfg.Sources[1].VirtualSource.Playlist[0].Filter = "program-mask" }},
	} {
		cfg, err := web.readAppliedRevision(revision)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("initial %s revision: %v", test.name, err)
		}
		command := virtualsource.ProgramCommand{Action: "restart"}
		if _, err := gateway.ControlEditorProgram(cfg, "program", command); !errors.Is(err, virtualsource.ErrProgramUnavailable) {
			t.Fatalf("idle program: %v", err)
		}
		test.edit(cfg)
		if _, err := gateway.ControlEditorProgram(cfg, "program", command); !errors.Is(err, app.ErrProgramRevision) {
			t.Errorf("%s applied an unconfirmed revision: %v", test.name, err)
		}
	}
	for _, test := range []struct {
		body, version string
		want          int
	}{
		{`{"source":"program","action":"restart"}`, "stale", http.StatusConflict},
		{`{"source":"program","action":"restart","file":"bad"}`, revision, http.StatusBadRequest},
		{`{"source":"program","action":"seek","position_ms":1.5}`, revision, http.StatusBadRequest},
		{`{"source":"camera","action":"restart"}`, revision, http.StatusUnprocessableEntity},
	} {
		req := assetRequest(web, "/api/virtual-program", http.MethodPost, []byte(test.body))
		req.Header.Set("X-Config-Revision", test.version)
		out := httptest.NewRecorder()
		web.ServeHTTP(out, req)
		if out.Code != test.want || test.want == http.StatusConflict && out.Header().Get("X-Config-Revision") != revision {
			t.Errorf("%s: got HTTP %d, expected %d and current revision for conflicts", test.body, out.Code, test.want)
		}
	}
	stream := open(revision)
	defer stream.Body.Close()
	mediaType, params, err := mime.ParseMediaType(stream.Header.Get("Content-Type"))
	if stream.StatusCode != http.StatusOK || err != nil || mediaType != "multipart/x-mixed-replace" || params["boundary"] == "" {
		t.Fatalf("preview did not start: HTTP %d, %s", stream.StatusCode, mediaType)
	}
	frames := multipart.NewReader(stream.Body, params["boundary"])
	part, err := frames.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	frame, err := jpeg.Decode(part)
	if err != nil {
		t.Fatal(err)
	}
	r, g, b, _ := frame.At(35, 35).RGBA()
	if r|g|b > 32*257 {
		t.Fatal("cue opened an unprotected frame")
	}
	current.Sources[1].VirtualSource.Playlist[0].DurationMS = 3500
	changed := historyYAML(t, current)
	if err := os.WriteFile(web.path, changed, 0600); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{revision, web.revision(changed)} {
		reply := open(version)
		reply.Body.Close()
		if reply.StatusCode != http.StatusConflict {
			t.Fatalf("stale or pending playlist returned HTTP %d, want 409", reply.StatusCode)
		}
	}
	if state := web.previewSlots.snapshot(); state.Active != 1 || state.Viewers != 1 {
		t.Fatalf("rejected requests changed cue allocation: %+v", state)
	}
	if err := gateway.Reload(changed); err != nil {
		t.Fatal(err)
	}
	for {
		part, err := frames.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("preview failed to close cleanly on playlist reload: %v", err)
		}
		if _, err := io.Copy(io.Discard, part); err != nil {
			t.Fatal(err)
		}
	}
	waitAssetLive(t, "preview decoder or reservation retained after playlist reload", 5*time.Second, func() bool {
		state := web.previewSlots.snapshot()
		return state.Active == 0 && state.Viewers == 0
	})
	if err := f.camera.waitForNoSessions(7 * time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestProgramConditionRevokesProtectedLiveCue(t *testing.T) {
	f := newLiveAssetFixture(t)
	f.addRoute(config.Filter{ID: "protected", Layers: []config.FilterLayer{{Type: "mask", X: 8, Y: 8, Width: 52, Height: 52}}})
	const key = "business:stage"
	f.config.Sources = append(f.config.Sources, config.Source{ID: "program", VirtualSource: &config.VirtualSource{
		Playlist: []config.VirtualItem{{Source: "camera", Filter: "protected", DurationMS: 6000,
			Condition: &config.AppearanceCondition{Key: key, Operator: "eq", Value: "1"}}},
	}, RTSPOutputs: []config.RTSPOutput{{Path: "channel", Username: "reader", Password: rand.Text()}}})
	web := f.api.server
	ctx, cancel := context.WithTimeout(t.Context(), 22*time.Second)
	defer cancel()
	gateway, done := startAssetBrowserGateway(t, ctx, web, f.config)
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(6 * time.Second):
			t.Error("live cue gateway did not stop")
		}
	}()
	_, revision, err := web.read()
	if err != nil {
		t.Fatal(err)
	}
	open := func(code int) *http.Response {
		t.Helper()
		request := assetRequest(web, programCuePath, http.MethodPost, []byte(programCueBody))
		request.RequestURI = ""
		request.Header.Set("X-Config-Revision", revision)
		response, err := http.DefaultClient.Do(request.WithContext(ctx))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { response.Body.Close() })
		if response.StatusCode != code {
			t.Fatalf("cue HTTP %d, expected %d", response.StatusCode, code)
		}
		return response
	}
	open(http.StatusConflict).Body.Close()
	permit := func(ttl time.Duration) {
		gateway.UpdateAppearanceVariable(key, app.AppearanceValue{JSON: []byte("1"), ExpiresAt: time.Now().Add(ttl)})
	}
	for _, expiry := range []bool{false, true} {
		permit(10 * time.Second)
		response := open(http.StatusOK)
		_, params, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if err != nil || params["boundary"] == "" {
			t.Fatal("missing cue boundary")
		}
		reader := multipart.NewReader(response.Body, params["boundary"])
		signatures := make(map[[32]byte]bool)
		for i := 0; i < 5; i++ {
			part, err := reader.NextPart()
			if err != nil {
				t.Fatal(err)
			}
			picture, err := jpeg.Decode(part)
			if err != nil {
				t.Fatal(err)
			}
			r, g, b, _ := picture.At(35, 35).RGBA()
			if r|g|b > 32*257 {
				t.Fatal("live cue lost privacy mask")
			}
			var pixels []byte
			for y := picture.Bounds().Dy() / 2; y < picture.Bounds().Dy(); y += 4 {
				for x := 0; x < picture.Bounds().Dx(); x += 4 {
					r, g, b, _ := picture.At(x, y).RGBA()
					pixels = append(pixels, byte(r>>8), byte(g>>8), byte(b>>8))
				}
			}
			signatures[sha256.Sum256(pixels)] = true
		}
		if len(signatures) < 3 {
			t.Fatal("live cue picture did not advance")
		}
		start := time.Now()
		if expiry {
			permit(240 * time.Millisecond)
		} else {
			gateway.UpdateAppearanceVariable(key, app.AppearanceValue{})
		}
		if _, err := io.Copy(io.Discard, response.Body); err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if elapsed := time.Since(start); elapsed > 2*time.Second || expiry && elapsed < 240*time.Millisecond {
			t.Fatalf("cue release delay %v, expiry %t", elapsed, expiry)
		}
		open(http.StatusConflict).Body.Close()
		waitAssetLive(t, "held cue decoder or reservation after variable revocation", 3*time.Second, func() bool {
			state := web.previewSlots.snapshot()
			return state.Active == 0 && state.Viewers == 0
		})
	}
	if err := f.camera.waitForNoSessions(7 * time.Second); err != nil {
		t.Fatal(err)
	}
}
