package config

import (
	"math"
	"slices"
	"strings"
	"testing"
)

const compositeExample = `sources:
  - id: gate
    composite:
      sources: [west, east]
    rtsp_outputs:
      - publish_url: rtsp://relay.invalid/gate
  - id: east
    url: rtsp://east.invalid/live
  - id: west
    url: rtsp://west.invalid/live
`

func TestCompositeDefaultsAndDemand(t *testing.T) {
	cfg, err := Parse([]byte(compositeExample))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	c := cfg.Sources[0].Composite
	if !slices.Equal(c.Sources, []string{"west", "east"}) || c.Columns != 2 || c.Width != 1280 || c.Height != 720 || c.FPS != 10 || c.BitrateKbps != 1500 {
		t.Fatalf("unexpected grid: %+v", c)
	}
	c.AudioSource = "west"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid audio source rejected: %v", err)
	}
	c.AudioSource = "gate"
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "audio_source") {
		t.Fatalf("audio source outside the composite was accepted: %v", err)
	}
	c.AudioSource = ""
	for _, s := range cfg.Sources {
		if !s.OnDemand {
			t.Fatalf("idle grid would pull %q", s.ID)
		}
	}
	cfg, err = Parse([]byte(compositeExample + "    rtsp_outputs: [{publish_url: rtsp://relay.invalid/west}]\n"))
	if err != nil || cfg.Sources[2].OnDemand {
		t.Fatalf("an independently published camera must retain its demand setting: %v", err)
	}
	cfg.Sources[0].Composite = &Composite{Sources: []string{"west", "east"}}
	if err := cfg.ValidateTemplate(); err != nil || cfg.Sources[0].Composite.FPS != 0 {
		t.Fatalf("validation modified the template or failed: %v", err)
	}
}

func TestCompositeValidation(t *testing.T) {
	for name, edit := range map[string]func(*Source){
		"single":            func(s *Source) { s.Composite.Sources = []string{"east"} },
		"unknown":           func(s *Source) { s.Composite.Sources[1] = "missing" },
		"audio not in grid": func(s *Source) { s.Composite.AudioSource = "gate" },
		"self":              func(s *Source) { s.Composite.Sources[1] = "gate" },
		"url":               func(s *Source) { s.URL = "rtsp://camera.invalid/secret" },
		"backup":            func(s *Source) { s.BackupURL = "rtsp://camera.invalid/secret" },
		"control":           func(s *Source) { s.ONVIF.Endpoint = "https://camera.invalid/secret" },
		"columns":           func(s *Source) { s.Composite.Columns = 3 },
		"uneven":            func(s *Source) { s.Composite.Width = 641 },
		"size":              func(s *Source) { s.Composite.Height = 1920 },
		"fps":               func(s *Source) { s.Composite.FPS = 31 },
		"bitrate":           func(s *Source) { s.Composite.BitrateKbps = -1 },
		"no output":         func(s *Source) { s.RTSPOutputs = nil },
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := Parse([]byte(compositeExample))
			if err != nil {
				t.Fatal(err)
			}
			edit(&cfg.Sources[0])
			if err := cfg.Validate(); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unexpected validation result: %v", err)
			}
		})
	}
	cfg, err := Parse([]byte(compositeExample))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Sources = append(cfg.Sources, Source{ID: "grid", Composite: &Composite{Sources: []string{"gate", "east"}}})
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "direct camera") {
		t.Fatalf("nested grid accepted: %v", err)
	}
	cfg.Sources = cfg.Sources[1:3]
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "output") {
		t.Fatalf("unreferenced source accepted: %v", err)
	}
}

func TestCompositeAllowsRepeatedCamera(t *testing.T) {
	cfg, err := Parse([]byte(compositeExample))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Sources[0].Composite.Sources = []string{"west", "west"}
	cfg.Sources = []Source{cfg.Sources[0], cfg.Sources[2]}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("same camera cannot fill multiple layout tiles: %v", err)
	}
	if !cfg.Sources[1].OnDemand {
		t.Fatal("a repeated tile must keep the camera in demand-driven mode")
	}
}

func TestCompositeTileTransformValidation(t *testing.T) {
	valid := CompositeTile{
		CropXPercent: 25, CropYPercent: 10, CropWidthPercent: 75, CropHeightPercent: 90,
		ScalePercent: 75, Rotation: 270, MirrorHorizontal: true, MirrorVertical: true,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid tile transform rejected: %v", err)
	}
	cases := map[string]CompositeTile{
		"negative crop":        {CropXPercent: -1},
		"crop outside frame":   {CropXPercent: 20, CropWidthPercent: 90},
		"oversized coordinate": {CropXPercent: int(^uint(0) >> 1), CropWidthPercent: 100},
		"crop too small":       {CropWidthPercent: 24},
		"scale too small":      {ScalePercent: 24},
		"scale too large":      {ScalePercent: 101},
		"invalid rotation":     {Rotation: 45},
		"brightness too large": {Brightness: 1.1},
		"non-finite contrast":  {Contrast: math.NaN()},
	}
	for name, transform := range cases {
		t.Run(name, func(t *testing.T) {
			if err := transform.Validate(); err == nil {
				t.Fatal("invalid tile transform accepted")
			}
		})
	}
	cfg, err := Parse([]byte(compositeExample))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Sources[0].Composite.TileTransforms = []CompositeTile{{}, {Rotation: 180}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("aligned tile transforms rejected: %v", err)
	}
	cfg.Sources[0].Composite.TileTransforms = []CompositeTile{{}}
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "one entry per source tile") {
		t.Fatalf("mismatched tile transform list accepted: %v", err)
	}
}

func TestCompositeWorkerDependency(t *testing.T) {
	cfg, err := Parse([]byte(compositeExample))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Filters = []Filter{{ID: "clock"}}
	cfg.Sources[0].RTSPOutputs[0].Filter = "clock"
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	cfg.FilterMaxWorkers = 2
	if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "filter_max_workers") {
		t.Fatalf("grid and downstream filter could exhaust their shared worker pool: %v", err)
	}
	cfg.Sources[0].RTSPOutputs[0].Filter = ""
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestCompositeFreeLayoutDelayAndSharedMasks(t *testing.T) {
	data := strings.Replace(compositeExample, "sources: [west, east]", `sources: [west, west]
      layout: free
      tile_transforms:
        - privacy_masks: [{x_percent: 10, y_percent: 20, width_percent: 30, height_percent: 40}]
        - x_percent: 65
          y_percent: 60
          width_percent: 35
          height_percent: 40
          delay_seconds: 2
          privacy_masks: [{x_percent: 10, y_percent: 20, width_percent: 30, height_percent: 40}]`, 1)
	cfg, err := Parse([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Sources = []Source{cfg.Sources[0], cfg.Sources[2]}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	c := cfg.Sources[0].Composite
	tile := c.Tile(1)
	if c.Layout != "free" || tile.DelaySeconds != 2 || tile.XPercent != 65 || tile.PrivacyMasks[0].WidthPercent != 30 {
		t.Fatalf("parsed layout incorrectly: %+v, tile: %+v", c, tile)
	}
	for name, edit := range map[string]func(*CompositeTile){
		"out of canvas":           func(t *CompositeTile) { t.XPercent++ },
		"oversized delay":         func(t *CompositeTile) { t.DelaySeconds = 61 },
		"missing repeated mask":   func(t *CompositeTile) { t.PrivacyMasks = nil },
		"different repeated mask": func(t *CompositeTile) { t.PrivacyMasks[0].WidthPercent-- },
		"mask outside source":     func(t *CompositeTile) { t.PrivacyMasks[0].WidthPercent = 100 },
	} {
		t.Run(name, func(t *testing.T) {
			copy := *c
			copy.TileTransforms = slices.Clone(c.TileTransforms)
			copy.TileTransforms[1].PrivacyMasks = slices.Clone(tile.PrivacyMasks)
			edit(&copy.TileTransforms[1])
			if err := copy.Validate(); err == nil {
				t.Fatal("unsafe composite configuration accepted")
			}
		})
	}
}
