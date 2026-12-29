package app

import (
	"errors"
	"slices"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

const MaxDetectionBoxes = 8

var (
	ErrInvalidDetections    = errors.New("invalid detections or filter layer limit exceeded")
	ErrDetectionRate        = errors.New("detection changes require a one second interval")
	errDetectionUnavailable = errors.New("detection output or image size unavailable")
)

// DetectionBox is measured in pixels after the permanent layers and before
// any scheduled layers or final scaling. It cannot supply filter syntax.
type DetectionBox struct {
	X, Y, Width, Height int
}

// Protected by Gateway.mu, including the expiry callback. Only variants that
// have received detections need this state. A clear retains just the cooldown.
type detectionState struct {
	boxes   []DetectionBox
	changed time.Time
	timer   *time.Timer
}

func (v *variant) discardDetections() {
	if v.detections != nil && v.detections.timer != nil {
		v.detections.timer.Stop()
	}
	v.detections = nil
}

// UpdateDetections replaces a complete event snapshot. Renewing the same
// boxes extends their lifetime without disturbing the active encoder.
func (g *Gateway) UpdateDetections(sourceID, filterID string, ttlSeconds int, boxes []DetectionBox) error {
	if Lite || g == nil {
		return errDetectionUnavailable
	}
	if sourceID == "" || filterID == "" || ttlSeconds < 1 || ttlSeconds > 60 || boxes == nil || len(boxes) > MaxDetectionBoxes {
		return ErrInvalidDetections
	}
	for _, b := range boxes {
		if b.X < 0 || b.Y < 0 || b.Width < 2 || b.Height < 2 || b.Width > 8192-b.X || b.Height > 8192-b.Y {
			return ErrInvalidDetections
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	in := g.inputs[sourceID]
	if in == nil || in.cfg.Disabled || in.ctx.Err() != nil {
		return errDetectionUnavailable
	}
	v := in.variants[filterID]
	if v == nil || v.ctx.Err() != nil {
		return errDetectionUnavailable
	}
	if len(boxes) > 0 {
		video := in.snapshot().Video
		width, height := detectionSize(v.spec, video.Width, video.Height)
		if width <= 0 || height <= 0 {
			return errDetectionUnavailable
		}
		for _, b := range boxes {
			if b.X+b.Width > width || b.Y+b.Height > height {
				return ErrInvalidDetections
			}
		}
	}
	prev := v.detections
	if prev == nil && len(boxes) == 0 {
		return nil
	}
	changedBoxes := prev == nil || !slices.Equal(prev.boxes, boxes)
	next := &detectionState{}
	if prev != nil && slices.Equal(prev.boxes, boxes) {
		if len(boxes) == 0 {
			return nil
		}
		next.boxes, next.changed = prev.boxes, prev.changed
	} else {
		if prev != nil && time.Since(prev.changed) < time.Second {
			return ErrDetectionRate
		}
		spec := withDetections(v.spec, boxes)
		if err := config.ValidateFilter(spec); err != nil {
			return ErrInvalidDetections
		}
		next.boxes, next.changed = slices.Clone(boxes), time.Now()
	}
	v.discardDetections()
	v.detections = next
	if changedBoxes {
		v.restart(v.effectiveSpec(time.Now()), in.source.Fanout, g.filterLimiter, false)
	}
	if len(boxes) > 0 {
		next.timer = time.AfterFunc(time.Duration(ttlSeconds)*time.Second, func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			// Stop may race an already queued callback. Never clear a renewal
			// or restore a superseded privacy template after reload.
			if v.detections != next || v.ctx.Err() != nil {
				return
			}
			next.boxes, next.timer, next.changed = nil, nil, time.Now()
			v.restart(v.effectiveSpec(time.Now()), in.source.Fanout, g.filterLimiter, false)
		})
	}
	return nil
}

// DetectionFrames subscribes only to the currently annotated branch. A
// camera replacement, filter reload, expiry or another event invalidates a
// pending screenshot, even when the output fanout itself survives the edit.
func (g *Gateway) DetectionFrames(source, filterID string, boxes []DetectionBox) (media.Subscriber, func() bool, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	in := g.inputs[source]
	if in == nil || len(boxes) == 0 {
		return media.Subscriber{}, nil, false
	}
	v := in.variants[filterID]
	if v == nil || v.detections == nil || !slices.Equal(v.detections.boxes, boxes) {
		return media.Subscriber{}, nil, false
	}
	worker := v.done
	sub, ok := v.output.SubscribeUnits(v.ctx)
	valid := func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return v.ctx.Err() == nil && v.done == worker && v.detections != nil && slices.Equal(v.detections.boxes, boxes)
	}
	return sub, valid, ok
}

func detectionSize(spec config.Filter, width, height int) (int, int) {
	for _, layer := range spec.Layers {
		if layer.Disabled {
			continue
		}
		switch layer.Type {
		case "crop", "resize":
			width, height = layer.Width, layer.Height
		case "rotate":
			if layer.Angle != 180 {
				width, height = height, width
			}
		}
	}
	return width, height
}

func withDetections(spec config.Filter, boxes []DetectionBox) config.Filter {
	spec.Layers = slices.Clip(spec.Layers)
	for _, b := range boxes {
		spec.Layers = append(spec.Layers, config.FilterLayer{Type: "box", X: b.X, Y: b.Y, Width: b.Width, Height: b.Height})
	}
	return spec
}
