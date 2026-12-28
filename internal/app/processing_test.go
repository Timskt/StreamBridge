//go:build !lite && !liteweb

package app

import (
	"encoding/json"
	"strings"
	"testing"

	"streambridge/internal/config"
)

func TestProcessingBranches(t *testing.T) {
	if got := (*Gateway)(nil).ProcessingStatus(); len(got) != 0 {
		t.Fatal("standalone editor should have no encoders")
	}
	g := &Gateway{inputs: map[string]*input{
		"camera": {variants: map[string]*variant{"timestamp": {spec: config.Filter{ID: "not-exported"}}, "mask": {}}, virtuals: map[string]*variant{"detail": {}}},
		"raw":    {},
	}}
	result := g.ProcessingStatus()
	if len(result) != 3 || result[0].Filter != "mask" || result[1].Filter != "timestamp" || result[2].Source != "camera#detail" {
		t.Fatalf("unexpected branches %+v", result)
	}
	raw, err := json.Marshal(result)
	if err != nil || strings.Contains(string(raw), "not-exported") || !strings.Contains(string(raw), `"state":"idle"`) {
		t.Fatalf("unexpected processing status: %s (%v)", raw, err)
	}
}
