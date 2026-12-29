package app

import (
	"streambridge/internal/config"
	"testing"
)

func TestRenderSpecPreservesOverlayOwnershipAndVisualSettings(t *testing.T) {
	layers := []config.FilterLayer{
		{Type: "text", File: "sensor.json", Group: "status", Data: &config.OverlayData{Variable: "camera:temperature", Field: "value", Suffix: " C"}},
		{Type: "mask", Group: "privacy", Width: 36, Height: 20},
	}
	spec := config.Filter{Layers: layers, Scenes: []config.FilterScene{{Layers: layers}}, DirectorScenes: []config.DirectorScene{{Layers: layers}}}
	render := renderSpec(spec)
	for _, source := range [][]config.FilterLayer{spec.Layers, spec.Scenes[0].Layers, spec.DirectorScenes[0].Layers} {
		if source[0].Data.Variable != "camera:temperature" || source[0].Group != "status" || source[1].Group != "privacy" {
			t.Fatal("changed the configured template")
		}
	}
	for _, active := range [][]config.FilterLayer{render.Layers, render.Scenes[0].Layers, render.DirectorScenes[0].Layers} {
		text, mask := active[0], active[1]
		if text.Data.Variable != "" || text.Group != "" || mask.Group != "" {
			t.Fatal("metadata remained in render spec")
		}
		if text.Data.Field != "value" || text.Data.Suffix != " C" || text.File != "sensor.json" || mask.Type != "mask" || mask.Width != 36 || mask.Height != 20 {
			t.Fatal("visual settings were lost")
		}
	}
}
