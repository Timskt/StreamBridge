//go:build !lite && !liteweb

package filter

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"streambridge/internal/config"
)

func TestJSONOverlayRefresh(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	file := "sensor.json"
	spec := config.Filter{ID: "threshold", Layers: []config.FilterLayer{
		{Type: "text", Color: "#ffffff", File: file, Data: &config.OverlayData{Field: "sensor.t", Max: new(30.0), Suffix: "℃"}},
		{Type: "text", Color: "#ff0000", File: file, Data: &config.OverlayData{Field: "sensor.t", Min: new(30.0), Suffix: "℃"}},
	}}
	a, err := prepareAssets(t.Context(), spec, false)
	if err != nil {
		t.Fatal(err)
	}
	defer a.close()
	if len(a.sources) != 1 || len(a.dynamic) != 2 {
		t.Fatal("threshold layers should read the same snapshot")
	}
	for _, tc := range []struct{ raw, normal, high string }{
		{`{"sensor":{"t":29.9}}`, "29.9℃", " "},
		{`{"sensor":{"t":30}}`, " ", "30℃"},
		{`{"sensor":`, " ", " "},
		{`{"sensor":{"t":32}}`, " ", "32℃"},
		{`{}`, " ", " "},
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(tc.raw), 0600); err != nil {
			t.Fatal(err)
		}
		a.nextCheck = time.Time{}
		if err := a.refresh(); err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{tc.normal, tc.high} {
			if got, err := os.ReadFile(a.dynamic[i].local); err != nil || string(got) != want {
				t.Fatalf("value %s layer %d got %q want %q: %v", tc.raw, i, got, want, err)
			}
		}
	}
}

func TestJSONOverlayThresholdColors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STREAMBRIDGE_ASSETS", dir)
	const file = "sensor.json"
	spec := config.Filter{ID: "sensor", Layers: []config.FilterLayer{
		{Type: "mask", Width: chartW, Height: chartH},
		{Type: "text", Size: 48, File: file, Color: "#ffffff", Data: &config.OverlayData{Field: "temp", Max: new(30.0)}},
		{Type: "text", Size: 48, File: file, Color: "#ff0000", Data: &config.OverlayData{Field: "temp", Min: new(30.0)}},
	}}
	input := chart(t)
	for _, tc := range []struct {
		snapshot string
		high     bool
	}{{`{"temp":29}`, false}, {`{"temp":30}`, true}} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(tc.snapshot), 0600); err != nil {
			t.Fatal(err)
		}
		out := applyFilter(t, spec, input)
		pixels := decodePictures(t, out, chartW, chartH)
		const size = chartW * chartH
		var white, red int
		for _, v := range pixels[:size] {
			if v > 210 {
				white++
			}
		}
		for _, v := range pixels[5*size/4 : 3*size/2] {
			if v > 200 {
				red++
			}
		}
		if tc.high && (red < 30 || white > 10) || !tc.high && (white < 100 || red > 10) {
			t.Fatalf("unexpected threshold color high=%t white=%d red=%d", tc.high, white, red)
		}
	}
}
