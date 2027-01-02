package enhance

import (
	"image"
	"image/color"
	"slices"
	"testing"
	"time"

	"streambridge/internal/config"
)

func singleEnvironment(e *config.Enhancement, raw string, expires time.Time) *Environment {
	return ReadEnvironment(e, func(string) ([]byte, time.Time) { return []byte(raw), expires })
}

func TestControllerModesLockAndExpiringEnvironment(t *testing.T) {
	now := time.Date(2026, 12, 31, 6, 0, 0, 0, time.UTC)
	strength := 100
	settings := &config.Enhancement{Mode: "auto", Gamma: 1.2, Strength: &strength, Locked: true, Environment: &config.EnhancementEnvironment{Variable: "business:weather", Kind: "weather"}}
	controller := New(settings)
	if state := controller.Snapshot(); state.Reason != "locked" || !state.Held || state.Gamma != 1.2 {
		t.Fatalf("locked mode: %+v", state)
	}
	var frame [Pixels]byte
	for index := range frame {
		frame[index] = 40
	}
	controller.Sample(&frame, now)
	controller.Configure(settings, now)
	controller.SetEnvironment(singleEnvironment(settings, `"night"`, now.Add(time.Second)))
	controller.Configure(&config.Enhancement{Mode: "auto", Strength: &strength, Environment: settings.Environment}, now)
	controller.Sample(&frame, now)
	if state := controller.Snapshot(); state.Environment != "weather" || state.Reason != "dark" || state.Samples != 2 {
		t.Fatalf("valid environment hint: %+v", state)
	}
	controller.SetEnvironment(singleEnvironment(settings, `"night"`, now))
	controller.Sample(&frame, now.Add(time.Second))
	if state := controller.Snapshot(); state.Environment != "fallback" {
		t.Fatalf("expired environment must fall back to pixels: %+v", state)
	}
	controller.SetEnvironment(singleEnvironment(settings, `"outside-value-accepted"`, now.Add(time.Minute)))
	controller.Sample(&frame, now.Add(2*time.Second))
	if state := controller.Snapshot(); state.Environment != "fallback" {
		t.Fatalf("unrecognized environment value must be ignored: %+v", state)
	}
}

func TestEnhancementFlashRateOverrideAndNeutral(t *testing.T) {
	now := time.Now()
	settings := &config.Enhancement{Mode: "auto", Strength: new(100)}
	c := New(settings)
	var frame [Pixels]byte
	step := func(value byte) *Status {
		for i := range frame {
			frame[i] = value
		}
		c.Sample(&frame, now)
		now = now.Add(time.Second)
		return c.Snapshot()
	}
	if s := step(32); !s.Held || s.Gamma != 1 {
		t.Fatalf("first sample: %+v", s)
	}
	if s := step(32); s.Held || s.Gamma != 1.12 {
		t.Fatalf("rate limit: %+v", s)
	}
	if s := step(250); !s.Held || s.Gamma != 1.12 {
		t.Fatalf("flash: %+v", s)
	}
	step(30)
	if s := step(95); s.Reason != "dark" || s.Gamma != 1.08 {
		t.Fatalf("hysteresis: %+v", s)
	}
	manual := *settings
	manual.Gamma, manual.OverrideUntil = 1.6, now.Add(time.Second).Format(time.RFC3339Nano)
	c.Configure(&manual, now)
	if s := step(50); s.Gamma != 1.6 || s.Reason != "override" {
		t.Fatalf("manual override: %+v", s)
	}
	if s := step(50); s.Reason != "dark" {
		t.Fatalf("override did not expire: %+v", s)
	}
	neutral := *settings
	neutral.Strength = new(0)
	c.Configure(&neutral, now)
	if s := c.Snapshot(); s.Gamma != 1 || s.ContrastGain != 0 {
		t.Fatalf("zero strength: %+v", s)
	}
}

func TestEnhancementTypedHintsTTL(t *testing.T) {
	now := time.Now()
	for kind, raw := range map[string]string{"lux": "42.5", "daylight": "false", "weather": `"rain"`} {
		e := &config.Enhancement{Mode: "auto", Environment: &config.EnhancementEnvironment{Kind: kind, Variable: "camera:outside"}}
		c := New(e)
		c.SetEnvironment(singleEnvironment(e, raw, now.Add(time.Second)))
		c.Sample(new([Pixels]byte), now)
		if c.Snapshot().Environment != kind {
			t.Fatal(kind)
		}
		c.Sample(new([Pixels]byte), now.Add(time.Second))
		if c.Snapshot().Environment != "fallback" {
			t.Fatal("stale hint:", kind)
		}
	}
}

func TestEnhancementQualityAlertRequiresFreshSamples(t *testing.T) {
	now := time.Now()
	e := &config.Enhancement{Mode: "analyze", SampleSeconds: 1, AlertBelow: 80}
	c := New(e)
	var dark, clear [Pixels]byte
	for i := range clear {
		clear[i] = 128 + byte(i/config.MeterWidth*2)
	}
	check := func(at time.Time, known, raised bool) {
		t.Helper()
		a := c.QualityAlert(at)
		if a.Known != known || a.Raised != raised || a.Known && (a.Threshold != 80 || (a.Score < a.Threshold) != a.Raised) {
			t.Fatalf("at %s: %+v", at.Sub(now), a)
		}
	}
	check(now, false, false)
	c.Sample(&dark, now)
	c.Sample(&dark, now.Add(time.Second))
	check(now.Add(time.Second), false, false)
	c.Sample(&dark, now.Add(2*time.Second))
	check(now.Add(2*time.Second), true, true)
	check(now.Add(5*time.Second+time.Millisecond), false, false)
	c.Sample(&dark, now.Add(6*time.Second))
	check(now.Add(6*time.Second), false, false)
	c.Sample(&dark, now.Add(7*time.Second))
	c.Sample(&dark, now.Add(8*time.Second))
	check(now.Add(8*time.Second), true, true)
	c.Sample(&clear, now.Add(9*time.Second))
	check(now.Add(9*time.Second), true, false)
	c.Sample(&dark, now.Add(10*time.Second))
	check(now.Add(10*time.Second), false, false)
	disabled := *e
	disabled.AlertBelow = 0
	c.Configure(&disabled, now.Add(11*time.Second))
	check(now.Add(11*time.Second), false, false)
	c.Configure(e, now.Add(12*time.Second))
	check(now.Add(12*time.Second), false, false)
	c.Sample(&clear, now.Add(12*time.Second))
	c.Sample(&clear, now.Add(13*time.Second))
	check(now.Add(13*time.Second), false, false)
	c.Sample(&clear, now.Add(14*time.Second))
	check(now.Add(14*time.Second), true, false)
}

func TestEnhancementReferenceAlertAndHourlyBaseline(t *testing.T) {
	now := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	e := &config.Enhancement{Mode: "analyze", Baseline: true, AlertBelow: 80, ReferenceFile: "sample.png"}
	c := New(e)
	img := image.NewGray(image.Rect(0, 0, 64, 36))
	var frame [Pixels]byte
	for i := range frame {
		if i%64 >= 32 {
			frame[i] = 180
		} else {
			frame[i] = 64
		}
		img.SetGray(i%64, i/64, color.Gray{Y: frame[i]})
	}
	c.SetReference(ReferenceImage(img, e.MeterMask()), now)
	for i := range 8 {
		c.Sample(&frame, now.Add(time.Duration(i)*time.Second))
	}
	s := c.Snapshot()
	if s.Alert || s.Baseline.Samples != 7 || s.Mean != 122 || s.Reference.Mean != s.Mean || s.RegionSpan != 116 || s.Entropy != 1 {
		t.Fatalf("reference: %+v", s)
	}
	s.Reference.Mean, s.Baseline.Mean = 1, 1
	if now := c.Snapshot(); now.Reference.Mean != 122 || now.Baseline.Mean != 122 {
		t.Fatal("snapshot aliases controller")
	}
	for i := range 3 {
		c.Sample(new([Pixels]byte), now.Add(time.Duration(i+10)*time.Second))
		if s = c.Snapshot(); s.Alert != (i == 2) || !slices.Contains(s.Health, "view_changed") || !slices.Contains(s.Health, "baseline_deviation") {
			t.Fatalf("alert %d %+v", i, s)
		}
	}
	c.Sample(&frame, now.Add(time.Hour))
	if s = c.Snapshot(); s.Alert || s.Baseline.Hour != 0 || s.Baseline.Samples != 0 {
		t.Fatalf("new hour %+v", s)
	}
}

func TestEnhancementHourlyBaselineRejectsRepeatedOutliers(t *testing.T) {
	now := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	c := New(&config.Enhancement{Mode: "analyze", Baseline: true})
	var normal, flat, dim [Pixels]byte
	for i := range Pixels {
		normal[i] = 92 + 48*byte((i%64+i/64)%2)
		flat[i], dim[i] = 116, 30
	}
	for i := range 6 {
		c.Sample(&normal, now.Add(time.Duration(i)*time.Second))
	}
	first := c.hourly.buckets[23]
	for i := range 4 {
		c.Sample(&flat, now.Add(time.Duration(6+i)*time.Second))
		s := c.Snapshot()
		if b := s.Baseline; b.Sample != "detail_outlier" || b.DetailSamples != min(i+1, 3) || b.SharpnessDelta != -100 || b.Samples != 6 {
			t.Fatalf("unexpected evidence after sample %d: %+v", i, b)
		}
		if slices.Contains(s.Health, "baseline_detail_deviation") != (i >= 2) || c.hourly.buckets[23] != first {
			t.Fatalf("outlier changed the baseline or confirmed too early: %+v, %+v", s.Baseline, s.Health)
		}
	}
	c.Sample(&dim, now.Add(10*time.Second))
	if s := c.Snapshot(); s.Baseline.Sample != "exposure_outlier" || s.Baseline.DetailSamples != 0 || c.hourly.buckets[23] != first {
		t.Fatalf("exposure outlier: %+v", s.Baseline)
	}
	c.Sample(&flat, now.Add(11*time.Second))
	if s := c.Snapshot(); s.Baseline.DetailSamples != 1 {
		t.Fatalf("detail trend did not restart: %+v", s.Baseline)
	}
	for i := range normal {
		normal[i] += 14
	}
	c.Sample(&normal, now.Add(12*time.Second))
	updated := c.hourly.buckets[23]
	if s := c.Snapshot(); s.Baseline.Sample != "accepted" || s.Baseline.DetailSamples != 0 || s.Baseline.MeanDelta != 14 ||
		updated.Samples != 7 || updated.Mean != 118 || updated.Last <= first.Last {
		t.Fatalf("ordinary update: %+v, bucket %+v", s.Baseline, updated)
	}
	// Old reference samples expire even when an outlying scene persists.
	c.Sample(&flat, now.Add(BaselineTTL+13*time.Second))
	if s := c.Snapshot(); s.Baseline.Hour != 23 || s.Baseline.Sample != "accepted" || s.Baseline.Samples != 0 || s.Baseline.Sharpness != 0 {
		t.Fatalf("stale reference survived: %+v", s.Baseline)
	}
}

func BenchmarkEnhancementMeter(b *testing.B) {
	c := New(&config.Enhancement{Mode: "auto", Baseline: true})
	var frame [Pixels]byte
	for i := range frame {
		frame[i] = byte(i)
	}
	now := time.Now()
	b.ReportAllocs()
	for b.Loop() {
		c.Sample(&frame, now)
		now = now.Add(time.Second)
	}
}

func TestControllerMeteringRegionsAndReferenceSummary(t *testing.T) {
	settings := &config.Enhancement{Mode: "analyze", Reference: 1, Regions: []config.MeteringRegion{
		{X: 0, Y: 0, Width: 50, Height: 100},
		{X: 0, Y: 0, Width: 10, Height: 100, Exclude: true},
	}}
	controller := New(settings)
	var frame [Pixels]byte
	for index := range frame {
		frame[index] = 250
	}
	for y := range config.MeterHeight {
		for x := range config.MeterWidth {
			if x >= 6 && x < 32 {
				frame[y*config.MeterWidth+x] = 80
			}
		}
	}
	now := time.Now()
	controller.Sample(&frame, now)
	state := controller.Snapshot()
	if state.Coverage != 41 || state.Mean != 80 || state.Reference == nil || *state.Reference != state.Stats || !state.ReferenceAt.Equal(now) {
		t.Fatalf("region mask or statistical reference: %+v", state)
	}
	if controller.Code() != 7*25+12 {
		t.Fatal("analysis mode must publish a neutral adjustment")
	}
	updated := *settings
	updated.Regions = []config.MeteringRegion{{Width: 50, Height: 50, Exclude: true}}
	controller.Configure(&updated, now.Add(time.Second))
	if state := controller.Snapshot(); state.Samples != 0 || state.Reference != nil {
		t.Fatalf("changing regions must reset per-view statistical reference: %+v", state)
	}
}
