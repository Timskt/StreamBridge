//go:build !lite && !liteweb

package editor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestCanvasWidgetBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_WIDGET_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_WIDGET_BROWSER=1 with Playwright and Chromium")
	}
	runMaskedLayerBrowser(t, "widget-live-smoke.cjs", func(t *testing.T, l config.FilterLayer) {
		if l.Width != 240 || l.Height != 96 || l.X != 0 || l.Y != 0 || l.Widget == nil || l.Widget.Kind != "progress" ||
			l.Widget.Variable != "business:load" || l.Widget.Title != "设备负载" || l.Widget.Unit != "%" || l.Widget.RefreshMS != 500 {
			t.Fatal("YAML widget settings differ from the applied browser edit")
		}
	})
}

func TestCanvasWidgetQRBrowserAgainstLiveGateway(t *testing.T) {
	if os.Getenv("STREAMBRIDGE_WIDGET_BROWSER") != "1" {
		t.Skip("set STREAMBRIDGE_WIDGET_BROWSER=1 with Playwright and Chromium")
	}
	runMaskedLayerBrowser(t, "widget-qr-live-smoke.cjs", func(t *testing.T, l config.FilterLayer) {
		if l.Width != 160 || l.Height != 160 || l.X != 0 || l.Y != 0 || l.Widget == nil || l.Widget.Kind != "qr" ||
			l.Widget.Variable != "business:public_code" || l.Widget.Text != "" || l.Widget.RefreshMS != 500 {
			t.Fatal("YAML QR binding differs from the applied browser edit")
		}
	})
}

func runMaskedLayerBrowser(t *testing.T, script string, verify func(*testing.T, config.FilterLayer)) {
	t.Helper()
	browserTmp := os.TempDir()
	for _, device := range []string{"desktop", "phone"} {
		t.Run(device, func(t *testing.T) {
			f := newLiveAssetFixture(t)
			f.addRoute(config.Filter{ID: "panel", Layers: []config.FilterLayer{{Type: "mask", X: 260, Y: 8, Width: 48, Height: 48}}})
			web := f.api.server
			ctx, stop := context.WithCancel(t.Context())
			_, done := startAssetBrowserGateway(t, ctx, web, f.config)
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
			testCtx, cancel := context.WithTimeout(ctx, 55*time.Second)
			defer cancel()
			cmd := exec.CommandContext(testCtx, "node", filepath.Join("..", "..", "scripts", script))
			cmd.Env = append(os.Environ(), "TMPDIR="+browserTmp, "TMP="+browserTmp, "TEMP="+browserTmp,
				"STREAMBRIDGE_LIVE_URL="+web.Address(), "STREAMBRIDGE_LIVE_CODE="+web.code, "STREAMBRIDGE_LAYOUT="+device)
			output, err := cmd.CombinedOutput()
			message := strings.ReplaceAll(string(output), web.code, "[redacted]")
			if err != nil {
				t.Fatalf("%s: %v %s", script, err, message)
			}
			t.Log(strings.TrimSpace(message))
			f.requireRetired()
			cfg, _, err := web.read()
			if err != nil || len(cfg.Filters) != 1 || len(cfg.Filters[0].Layers) != 2 {
				t.Fatal("applied layer was not saved")
			}
			verify(t, cfg.Filters[0].Layers[1])
			t.Log("one camera PLAY, no remaining owner, session or staged raster, settings round-tripped through YAML")
		})
	}
}
