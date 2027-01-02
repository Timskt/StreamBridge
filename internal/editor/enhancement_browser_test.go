//go:build !lite && !liteweb

package editor

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"image/color"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/enhance"
)

func TestEnhancementBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_ENHANCEMENT_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_ENHANCEMENT_BROWSER=1 with Playwright and Chromium")
	}
	// Chromium creates a Unix-domain SingletonSocket below TMPDIR. Go's
	// per-test directory can make that path exceed the kernel limit, so keep
	// the browser scratch root short while retaining t.TempDir for fixtures.
	browserTmp := os.TempDir()
	for _, device := range []string{"desktop", "phone"} {
		t.Run(device, func(t *testing.T) {
			f := newLiveAssetFixture(t)
			stateDir := t.TempDir()
			if err := os.Chmod(stateDir, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("STREAMBRIDGE_ENHANCEMENT_STATE", stateDir)
			f.picture("directory.png", color.Gray{Y: 80})
			f.addRoute(config.Filter{ID: "quality", Enhancement: &config.Enhancement{Mode: "manual", Gamma: .8, Strength: new(100), SampleSeconds: 1}})
			web := f.api.server
			sensor := rand.Text()
			accounts, err := json.Marshal([]monitorAccount{{ID: "lux-sensor", Role: "integration", Code: sensor,
				Write: []string{"business:light"}, Workflows: []string{"quality-watch"}}})
			if err != nil || web.ConfigureAccounts(string(accounts)) != nil {
				t.Fatal("configure local write-only sensor")
			}
			ctx, stop := context.WithCancel(t.Context())
			gateway, done := startAssetBrowserGateway(t, ctx, web, f.config)
			defer func() {
				stop()
				select {
				case err := <-done:
					if err != nil {
						t.Error(err)
					}
				case <-time.After(6 * time.Second):
					t.Error("gateway did not release workers")
				}
			}()
			testCtx, cancel := context.WithTimeout(ctx, 160*time.Second)
			defer cancel()
			cmd := exec.CommandContext(testCtx, "node", filepath.Join("..", "..", "scripts", "enhancement-live-smoke.cjs"))
			cmd.Env = append(os.Environ(), "TMPDIR="+browserTmp, "TMP="+browserTmp, "TEMP="+browserTmp,
				"STREAMBRIDGE_LIVE_URL="+web.Address(), "STREAMBRIDGE_LIVE_CODE="+web.code, "STREAMBRIDGE_LAYOUT="+device, "STREAMBRIDGE_SENSOR_CODE="+sensor)
			output, err := cmd.CombinedOutput()
			message := strings.NewReplacer(web.code, "[redacted]", sensor, "[redacted]").Replace(string(output))
			if err != nil {
				t.Fatalf("enhancement browser %v %s", err, message)
			}
			t.Log(strings.TrimSpace(message))
			if plays := f.camera.plays.Load(); plays != 1 {
				t.Fatalf("camera PLAY count: %d", plays)
			}
			if err := f.camera.waitForNoSessions(14 * time.Second); err != nil {
				t.Fatal(err)
			}
			waitAssetLive(t, "encoder and meter not reclaimed", 5*time.Second, func() bool {
				for _, branch := range gateway.ProcessingStatus() {
					if branch.PID != 0 || branch.State != "idle" || branch.Enhancement != nil {
						return false
					}
				}
				return true
			})
			waitAssetLive(t, "no applied hourly samples persisted after idle", 5*time.Second, func() bool {
				var saved struct{ Entries map[string]enhance.Baseline }
				raw, err := os.ReadFile(filepath.Join(stateDir, "streambridge-baselines.json"))
				if err != nil || json.Unmarshal(raw, &saved) != nil {
					return false
				}
				for _, hours := range saved.Entries {
					for _, bucket := range hours {
						if bucket.Current(time.Now()) {
							return true
						}
					}
				}
				return false
			})
			cfg, _, err := web.read()
			if err != nil || len(cfg.Filters) != 1 || cfg.Filters[0].Enhancement == nil {
				t.Fatal("applied enhancement settings were not persisted")
			}
			e := cfg.Filters[0].Enhancement
			if e.Gamma != 1.8 || len(e.Regions) != 1 || !e.Regions[0].Exclude || !e.Baseline || !e.PersistBaseline || !e.AutoColor || e.AlertBelow != 70 ||
				e.ReferenceFile != "sample.png" || e.Environment == nil || e.Environment.Variable != "business:light" || e.Environment.Kind != "lux" ||
				len(e.Zones) != 1 || e.Zones[0].Action != "detail" || e.Zones[0].Feather != 20 || e.Zones[0].X != 16.1 {
				t.Fatal("YAML settings differ from the last applied browser edit")
			}
			zone := e.Zones[0]
			if math.Abs(zone.Y-45) >= 1 || math.Abs(zone.Width-45) >= 1 || math.Abs(zone.Height-45) >= 1 {
				t.Fatalf("dragged region changed after saving: y=%g width=%g height=%g", zone.Y, zone.Width, zone.Height)
			}
			t.Log("one camera PLAY, no remaining camera sessions, encoder workers or meter state, applied settings round-tripped through YAML")
		})
	}
}
