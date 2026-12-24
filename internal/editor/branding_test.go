package editor

import (
	"testing"

	"streambridge/internal/app"
	"streambridge/internal/config"
)

func TestEditorBrandingRoundTripKeepsLiveMediaSettings(t *testing.T) {
	before := config.Config{
		Branding: config.Branding{Name: "流桥值守", Theme: "system", LogoFile: "logo.jpg", Accent: "#118877"},
		Sources: []config.Source{{ID: "camera", URL: "rtsp://127.0.0.1:8554/camera", RTSPOutputs: []config.RTSPOutput{{Path: "camera", Username: "viewer", Password: "fixture-only-password"}}}},
	}
	doc := mask(before, "revision")
	after, err := doc.Config.restore(before)
	if err != nil || after.Branding != before.Branding {
		t.Fatalf("branding was lost during editor round trip: %+v %v", after.Branding, err)
	}
	after.Branding.Name = "新名称"
	after.Branding.Theme = "dark"
	if app.RequiresRestart(&before, &after) {
		t.Fatal("browser branding requested a gateway restart")
	}
}
