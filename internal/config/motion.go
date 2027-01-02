package config

import (
	"errors"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxMotionTracks = 16

// MotionTrack is the console's portable format. Positions are normalized
// centers and zoom is relative to the final, already processed picture.
type MotionTrack struct {
	Version int           `yaml:"version" json:"version"`
	Frames  []MotionFrame `yaml:"frames" json:"frames"`
}

// MotionPlayback associates one running rendition with its progress reports.
// Epoch and runtime state are never serialized.
type MotionPlayback struct {
	MotionTrack
	Epoch uint64
}

// OutputMotion is saved with the template for reuse. Playback is always
// explicit and requires the live template to serve exactly one output.
type OutputMotion struct {
	ID    string      `yaml:"id" json:"id"`
	Name  string      `yaml:"name,omitempty" json:"name,omitempty"`
	Track MotionTrack `yaml:"track" json:"track"`
}

func validateOutputMotions(paths []OutputMotion) error {
	if len(paths) > MaxMotionTracks {
		return errors.New("filter supports up to 16 output motions")
	}
	seen := make(map[string]bool, len(paths))
	for _, path := range paths {
		if len(path.ID) > 48 || path.ID == "." || path.ID == ".." || !safeSIPToken.MatchString(path.ID) || seen[path.ID] {
			return errors.New("output motion requires a unique token id of 1-48 bytes")
		}
		if len(path.Name) > 128 || !utf8.ValidString(path.Name) || strings.IndexFunc(path.Name, unicode.IsControl) >= 0 {
			return errors.New("output motion name must be up to 128 UTF-8 bytes without control characters")
		}
		if err := path.Track.Validate(); err != nil {
			return err
		}
		seen[path.ID] = true
	}
	return nil
}

type MotionFrame struct {
	AtMS int     `yaml:"at_ms" json:"at_ms"`
	X    float64 `yaml:"x" json:"x"`
	Y    float64 `yaml:"y" json:"y"`
	Zoom float64 `yaml:"zoom" json:"zoom"`
}

func (m MotionTrack) Validate() error {
	if m.Version != 1 || len(m.Frames) < 2 || len(m.Frames) > 401 {
		return errors.New("motion requires version 1 and 2-401 frames")
	}
	if m.Frames[0].AtMS != 0 {
		return errors.New("motion frames must start at zero")
	}
	previous := -1
	for _, frame := range m.Frames {
		if frame.AtMS <= previous || frame.AtMS > 60000 {
			return errors.New("motion at_ms must strictly increase up to 60000")
		}
		if !motionInRange(frame.X, 0, 1) || !motionInRange(frame.Y, 0, 1) || !motionInRange(frame.Zoom, 1, 8) {
			return errors.New("motion coordinates must be finite in 0-1 and zoom in 1-8")
		}
		previous = frame.AtMS
	}
	return nil
}

func motionInRange(value, lower, upper float64) bool {
	return !math.IsNaN(value) && value >= lower && value <= upper
}

func (m MotionTrack) DurationMS() int {
	return m.Frames[len(m.Frames)-1].AtMS
}
