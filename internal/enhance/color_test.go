package enhance

import (
	"slices"
	"testing"
	"time"

	"streambridge/internal/config"
)

func colorBars(bias int) [Pixels * 3]byte {
	var data [Pixels * 3]byte
	for i := range Pixels {
		y := 84 + 72*(i/(Pixels/2))
		data[3*i], data[3*i+1], data[3*i+2] = byte(y+bias), byte(y), byte(y-bias)
	}
	return data
}

func TestEnhancementColorConvergenceAndNeutralModes(t *testing.T) {
	now := time.Now()
	e := config.Enhancement{Mode: "auto", AutoColor: true, Strength: new(100), Environment: &config.EnhancementEnvironment{Kind: "lux", Variable: "business:level"}}
	for _, bias := range []int{-12, 12} {
		c := New(&e)
		frame := colorBars(bias)
		for i := range 5 {
			c.SampleRGB(&frame, now)
			s := c.Snapshot().Color
			if s.RedBlue != bias*2 || s.Candidates != 100 || s.Correction != -bias*i/6 {
				t.Fatalf("cast %d sample %d: %+v", bias, i, s)
			}
			s.Correction = 123
		}
		locked := e
		locked.Locked = true
		c.Configure(&locked, now)
		frame = colorBars(0)
		c.SetEnvironment(singleEnvironment(&e, "5", now.Add(time.Second)))
		for range 4 {
			c.SampleRGB(&frame, now)
		}
		if s := c.Snapshot().Color; s.Correction != -bias*4/6 || s.State != "night_monochrome" {
			t.Fatalf("lock or night hint: %+v", s)
		}
		c.Configure(&e, now)
		for range 5 {
			c.SampleRGB(&frame, now.Add(time.Second))
		}
		if s := c.Snapshot().Color; s.Correction != 0 || s.State != "monochrome" {
			t.Fatalf("expired hint or neutral recovery: %+v", s)
		}
	}
	for _, mode := range []string{"analyze", "manual", "auto"} {
		settings := e
		settings.Mode = mode
		if mode == "auto" {
			settings.OverrideUntil = now.Add(time.Minute).Format(time.RFC3339)
		}
		c := New(&settings)
		frame := colorBars(12)
		for range 5 {
			c.SampleRGB(&frame, now)
		}
		if s := c.Snapshot().Color; s.Correction != 0 || s.State != "warm" || c.Code() >= 1000 {
			t.Fatalf("%s altered chroma: %+v", mode, s)
		}
	}
}

func TestEnhancementColorExclusionsAndEvidence(t *testing.T) {
	c := New(&config.Enhancement{Mode: "auto", AutoColor: true, Regions: []config.MeteringRegion{{Width: 50, Height: 100, Exclude: true}}})
	frame := colorBars(10)
	for i := range Pixels {
		if i%64 < 32 {
			frame[3*i], frame[3*i+2] = frame[3*i+2], frame[3*i]
		}
	}
	for range 3 {
		c.SampleRGB(&frame, time.Now())
	}
	if s := c.Snapshot(); s.Coverage != 50 || s.Color.RedBlue != 20 || s.Color.Correction >= 0 {
		t.Fatalf("excluded pixels affected chroma: %+v", s.Color)
	}
	for _, bias := range []int{10, 52} {
		frame := colorBars(bias)
		if bias == 10 {
			copy(frame[len(frame)/2:], frame[:len(frame)/2])
		}
		for range 6 {
			c.SampleRGB(&frame, time.Now())
		}
		if s := c.Snapshot().Color; s.State != "insufficient" || s.Correction != 0 {
			t.Fatalf("low diversity or saturated scene affected chroma: %+v", s)
		}
	}
}

func TestEnhancementDetailTrend(t *testing.T) {
	c := New(&config.Enhancement{Mode: "analyze", Reference: 1})
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var ref, local, flat [Pixels]byte
	for i := range Pixels {
		ref[i] = 72 + 96*byte((i%64+i/64)%2)
		local[i], flat[i] = ref[i], 120
		if i%64 >= 32 && i/64 < 18 {
			local[i] = 120
		}
	}
	c.Sample(&ref, now)
	for _, tc := range []struct {
		frame *[Pixels]byte
		area  string
	}{{&local, "ne"}, {&flat, "full"}, {&ref, ""}} {
		start := now.Add(time.Second)
		for i := range 3 {
			now = now.Add(time.Second)
			c.Sample(tc.frame, now)
			s := c.Snapshot()
			confirmed := i == 2 && tc.area != ""
			if !confirmed && s.DetailArea != "" || confirmed && s.DetailArea != tc.area ||
				slices.Contains(s.Health, "lost_detail") != (confirmed && tc.area == "full") ||
				slices.Contains(s.Health, "local_detail_loss") != (confirmed && tc.area == "ne") {
				t.Fatalf("sample %d want %q, got %+v", i, tc.area, s)
			}
			state := "observing"
			if confirmed {
				state = "confirmed"
			}
			want := DetailEvidence{State: state, Area: tc.area, Samples: i + 1, Since: start, Compared: 4, Reference: 288}
			if tc.area == "" {
				want = DetailEvidence{State: "no_trend", Compared: 4}
			}
			if s.Detail != want {
				t.Fatalf("sample %d evidence %+v, want %+v", i, s.Detail, want)
			}
		}
	}
	now = now.Add(time.Second)
	c.Sample(&local, now)
	if got := c.Snapshot().Detail; got.Samples != 1 || !got.Since.Equal(now) {
		t.Fatalf("recovery left a stale detail trend: %+v", got)
	}
}

func TestEnhancementDetailRejectsIncomparableSamples(t *testing.T) {
	var reference, dark, shifted, flat [Pixels]byte
	for i := range Pixels {
		// Reverse two quadrants with balanced global exposure so that the
		// spatial comparison, rather than an average, detects displacement.
		base := 64 + 96*(i%64/32)
		texture := 24 * ((i%64 + i/64) % 2)
		reference[i] = byte(base + texture)
		shifted[i] = byte(224 - base + texture)
		dark[i], flat[i] = 22, byte(base+12)
	}
	now := time.Now()
	for _, test := range []struct {
		name   string
		frame  *[Pixels]byte
		region []config.MeteringRegion
	}{
		{"exposure_changed", &dark, nil},
		{"view_changed", &shifted, nil},
		{"insufficient", &flat, []config.MeteringRegion{{Width: 25, Height: 25}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			c := New(&config.Enhancement{Mode: "analyze", Reference: 1, Regions: test.region})
			c.Sample(&reference, now)
			for i := range 4 {
				c.Sample(test.frame, now.Add(time.Duration(i+1)*time.Second))
				s := c.Snapshot()
				if s.Detail.State != test.name || s.Detail.Samples != 0 || s.DetailArea != "" || slices.Contains(s.Health, "lost_detail") {
					t.Fatalf("sample %d evidence %+v, health %v", i, s.Detail, s.Health)
				}
			}
		})
	}
}

func BenchmarkEnhancementColorMeter(b *testing.B) {
	c := New(&config.Enhancement{Mode: "auto", AutoColor: true, Baseline: true})
	frame := colorBars(12)
	now := time.Now()
	b.ReportAllocs()
	for b.Loop() {
		c.SampleRGB(&frame, now)
		now = now.Add(time.Second)
	}
}
