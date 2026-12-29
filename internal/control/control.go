package control

import (
	"context"
	"time"
)

type PTZMotion struct {
	Pan  float64
	Tilt float64
	Zoom float64
	Stop bool
	// MaxDuration caps the native camera timeout. Zero keeps the configured watchdog.
	MaxDuration time.Duration
}

type PTZ interface {
	Execute(context.Context, PTZMotion) error
	Close() error
}

type PTZCapabilities struct {
	PanTilt       bool      `json:"pan_tilt"`
	Zoom          bool      `json:"zoom"`
	Presets       bool      `json:"presets"`
	FocusAbsolute *PTZRange `json:"focus_absolute,omitempty"`
	Iris          *PTZRange `json:"iris,omitempty"`
}

type PTZRange struct {
	Min float64 `json:"min"`
	Max float64 `json:"max"`
}

func (r *PTZRange) Contains(value float64) bool {
	return r != nil && value >= r.Min && value <= r.Max
}

type PTZPreset struct {
	Token string `json:"token"`
	Name  string `json:"name"`
}

// OpticalCommand is a finite Web operation. Keep it separate from PTZMotion,
// which is also the command surface exposed to GB28181 DeviceControl.
type OpticalCommand struct {
	Action string
	Preset string
	Value  float64
}

func (o OpticalCommand) Check(c PTZCapabilities) error {
	var valid bool
	switch o.Action {
	case "goto_preset":
		if !c.Presets {
			return ErrPTZUnavailable
		}
		valid = o.Preset != "" && len(o.Preset) <= 128 && o.Value == 0
	case "focus":
		if c.FocusAbsolute == nil {
			return ErrPTZUnavailable
		}
		valid = o.Preset == "" && c.FocusAbsolute.Contains(o.Value)
	case "iris":
		if c.Iris == nil {
			return ErrPTZUnavailable
		}
		valid = o.Preset == "" && c.Iris.Contains(o.Value)
	}
	if !valid {
		return ErrPTZMotion
	}
	return nil
}

// PTZPosition carries the camera's coordinates in its native ONVIF space.
// Missing axes remain absent rather than appearing as zero.
type PTZPosition struct {
	Pan  *float64 `json:"pan,omitempty"`
	Tilt *float64 `json:"tilt,omitempty"`
	Zoom *float64 `json:"zoom,omitempty"`
}

type PTZDevice interface {
	PTZ
	Capabilities(context.Context) (PTZCapabilities, error)
	Position(context.Context) (PTZPosition, error)
}

type OpticalPTZDevice interface {
	OpticalCapabilities(context.Context) PTZCapabilities
	Presets(context.Context) ([]PTZPreset, error)
	// The boolean is true whenever a movement could have been sent, even
	// if its response was lost. Such a movement always requires Stop.
	Optical(context.Context, OpticalCommand) (bool, error)
	StopOptical(context.Context) error
}
