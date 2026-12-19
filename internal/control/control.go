package control

import "context"

type PTZMotion struct {
	Pan  float64
	Tilt float64
	Zoom float64
	Stop bool
}

type PTZ interface {
	Execute(context.Context, PTZMotion) error
	Close() error
}
