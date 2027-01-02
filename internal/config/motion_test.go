package config

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestOutputMotionValidationAndConfigRoundTrip(t *testing.T) {
	track := MotionTrack{Version: 1, Frames: []MotionFrame{{X: .5, Y: .5, Zoom: 1}, {AtMS: 60000, X: 1, Zoom: 8}}}
	filter := Filter{ID: "view", OutputMotions: []OutputMotion{{ID: "pan", Name: "入口", Track: track}}}
	if err := ValidateFilter(filter); err != nil {
		t.Fatal(err)
	}
	for _, codec := range []struct {
		encode func(any) ([]byte, error)
		decode func([]byte, any) error
	}{{yaml.Marshal, yaml.Unmarshal}, {json.Marshal, json.Unmarshal}} {
		filter.Motion = &MotionPlayback{MotionTrack: track, Epoch: 7}
		raw, err := codec.encode(filter)
		if err != nil {
			t.Fatal(err)
		}
		var restored Filter
		if err := codec.decode(raw, &restored); err != nil {
			t.Fatal(err)
		}
		if restored.Motion != nil || !reflect.DeepEqual(restored.OutputMotions, filter.OutputMotions) {
			t.Fatal("motion geometry was lost or runtime state was serialized")
		}
	}
	for _, update := range []func(*MotionTrack){
		func(track *MotionTrack) { track.Version = 2 },
		func(track *MotionTrack) { track.Frames[0].AtMS = 1 },
		func(track *MotionTrack) { track.Frames[1].AtMS = 0 },
		func(track *MotionTrack) { track.Frames[1].AtMS = 60001 },
		func(track *MotionTrack) { track.Frames[1].Zoom = 8.01 },
		func(track *MotionTrack) { track.Frames[1].X = math.NaN() },
		func(track *MotionTrack) { track.Frames[1].Y = math.Inf(1) },
		func(track *MotionTrack) { track.Frames = make([]MotionFrame, 402) },
	} {
		invalid := track
		invalid.Frames = append([]MotionFrame(nil), track.Frames...)
		update(&invalid)
		if err := invalid.Validate(); err == nil {
			t.Fatalf("accepted bad recording %+v", invalid)
		}
	}
	filter.OutputMotions = append(filter.OutputMotions, filter.OutputMotions[0])
	if err := ValidateFilter(filter); err == nil {
		t.Fatal("accepted duplicate output motion names")
	}
}
