package enhance

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestEnhancementCombinedEnvironmentTTL(t *testing.T) {
	now := time.Now()
	e := config.Enhancement{Mode: "auto", AutoColor: true, Strength: new(100), Environments: []config.EnhancementEnvironment{
		{Kind: "weather", Variable: "business:conditions"}, {Kind: "daylight", Variable: "camera:is_day"}, {Kind: "lux", Variable: "camera:illuminance"},
	}}
	read := func(key string) ([]byte, time.Time) {
		switch key {
		case "business:conditions":
			return []byte(`"night"`), now.Add(8 * time.Second)
		case "camera:is_day":
			return []byte("true"), now.Add(6 * time.Second)
		case "camera:illuminance":
			return []byte("1200"), now.Add(4 * time.Second)
		}
		t.Fatalf("unexpected read: %s", key)
		return nil, time.Time{}
	}
	c := New(&e)
	frame := colorBars(0)
	c.SetEnvironment(ReadEnvironment(&e, read))
	for i := range 3 {
		c.SampleRGB(&frame, now.Add(time.Duration(i)*time.Second))
	}
	for _, tc := range []struct {
		after  int
		kind   string
		inputs []string
		color  string
		gamma  float64
	}{
		{3, "combined", []string{"weather", "daylight", "lux"}, "monochrome", .96},
		{4, "combined", []string{"weather", "daylight"}, "monochrome", 1.04},
		{6, "weather", []string{"weather"}, "night_monochrome", 1.08},
		{8, "fallback", nil, "monochrome", 1},
	} {
		c.SampleRGB(&frame, now.Add(time.Duration(tc.after)*time.Second))
		s := c.Snapshot()
		if s.Environment != tc.kind || !slices.Equal(s.EnvironmentInputs, tc.inputs) || s.EnvironmentIgnored != 3-len(tc.inputs) ||
			s.Color.State != tc.color || s.Gamma != tc.gamma {
			t.Fatalf("at %d: %+v color=%+v", tc.after, s, s.Color)
		}
		data, err := json.Marshal(s)
		if err != nil || bytes.Contains(data, []byte("business:")) || bytes.Contains(data, []byte("camera:")) || bytes.Contains(data, []byte(`"night"`)) {
			t.Fatal("status contains raw external hints")
		}
		if len(s.EnvironmentInputs) != 0 {
			s.EnvironmentInputs[0] = "modified"
			if c.Snapshot().EnvironmentInputs[0] == "modified" {
				t.Fatal("status exposes mutable meter data")
			}
		}
	}
	// Rebinding must drop stale evidence even between configuring the worker
	// and the new snapshot arriving.
	changed := e
	changed.Environments = []config.EnhancementEnvironment{{Kind: "weather", Variable: "camera:weather"}}
	c.Configure(&changed, now.Add(time.Second))
	if c.Snapshot().Environment != "fallback" {
		t.Fatal("stale input survived a variable rename")
	}
	c.SetEnvironment(singleEnvironment(&changed, `"rain"`, now.Add(time.Hour)))
	c.SampleRGB(&frame, now.Add(10*time.Second))
	if s := c.Snapshot(); s.Environment != "weather" || s.EnvironmentIgnored != 0 || s.Gamma != 1.04 {
		t.Fatalf("new environment not applied: %+v", s)
	}
}

func TestEnhancementEnvironmentInvalidScalar(t *testing.T) {
	now := time.Now()
	for kind, invalid := range map[string][]string{
		"lux":      {`"210"`, "null", "-1", "250001", "1e350", "NaN", "[6]"},
		"weather":  {"true", `"rainy"`, `"rain"` + strings.Repeat(" ", 64), "{}", "null"},
		"daylight": {"null", "1", `"true"`, "false true"},
	} {
		e := &config.Enhancement{Mode: "auto", Environment: &config.EnhancementEnvironment{Kind: kind, Variable: "camera:test"}}
		c := New(e)
		for _, raw := range invalid {
			c.SetEnvironment(singleEnvironment(e, raw, now.Add(time.Hour)))
			c.Sample(new([Pixels]byte), now)
			if s := c.Snapshot(); s.Environment != "fallback" || s.EnvironmentIgnored != 1 || len(s.EnvironmentInputs) != 0 {
				t.Fatalf("invalid %s value became active", kind)
			}
		}
	}
}
