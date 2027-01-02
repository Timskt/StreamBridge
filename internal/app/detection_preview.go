package app

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"image"
	"strconv"
	"strings"
	"time"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

const detectionSampleTTL = 20 * time.Second

var ErrDetectionSample = errors.New("detection sample is unavailable or expired")

type DetectionPreviewBox struct {
	DetectionBox
	TrackID string
}

type PreviewDetectionBox struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Width   float64 `json:"width"`
	Height  float64 `json:"height"`
	TrackID string  `json:"track_id,omitempty"`
}

type PreviewDetections struct {
	Stream     string                `json:"stream"`
	State      string                `json:"state"`
	Reason     string                `json:"reason,omitempty"`
	Generation string                `json:"generation,omitempty"`
	ExpiresMS  int64                 `json:"expires_in_ms"`
	Boxes      []PreviewDetectionBox `json:"boxes"`
}

type detectionGeneration struct {
	boundary time.Time
	output   uint32
}

type detectionSample struct {
	token      string
	captured   time.Time
	width      int
	height     int
	inputW     int
	inputH     int
	generation detectionGeneration
}

// Only variants that receive opt-in sample requests allocate this state.
// No frames, encoder references, subscriber or expiry tasks are retained.
// Gateway.mu protects the one pending sample and one latest observation.
type previewDetectionState struct {
	sample     detectionSample
	lastSample time.Time
	generation detectionGeneration
	expires    time.Time
	boxes      []PreviewDetectionBox
	inputW     int
	inputH     int
}

func detectionStream(stream string) (sourceID, filterID string, ok bool) {
	sourceID, filterID, ok = strings.Cut(stream, "/")
	return sourceID, filterID, ok && config.ValidAccountID(sourceID) && config.ValidAccountID(filterID)
}

func (g *Gateway) DetectionSampleUnits(stream string) (media.Subscriber, error) {
	if Lite || g == nil {
		return media.Subscriber{}, ErrDetectionSample
	}
	sourceID, filterID, ok := detectionStream(stream)
	if !ok {
		return media.Subscriber{}, ErrDetectionSample
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	in, v := g.detectionVariant(sourceID, filterID)
	if v == nil || !v.output.Active() {
		return media.Subscriber{}, ErrDetectionSample
	}
	if state := v.previewDetections; state != nil {
		now := time.Now()
		if now.Sub(state.lastSample) < time.Second || state.sample.pending(detectionCurrent(in, v), now) {
			return media.Subscriber{}, ErrDetectionRate
		}
	}
	if sub, ok := v.output.SubscribeUnits(v.ctx); ok {
		return sub, nil
	}
	return media.Subscriber{}, ErrDetectionSample
}

func detectionCurrent(in *input, v *variant) detectionGeneration {
	return detectionGeneration{in.source.VideoContinuity(), v.output.Generation()}
}

func (sample detectionSample) pending(current detectionGeneration, now time.Time) bool {
	return sample.token != "" && now.Sub(sample.captured) < detectionSampleTTL && sample.generation == current
}

// The worker evaluates legacy minute schedules independently. Avoid guessing
// which geometry was rendered across a minute boundary. Director and unified
// appearance rules already change the output generation on each switch.
func detectionMasks(scratch []image.Rectangle, spec config.Filter, inputW, inputH, width, height int) ([]image.Rectangle, bool) {
	if spec.Motion != nil {
		// Motion transforms the already masked picture. The output's static
		// mask geometry is insufficient to authorize a moving sample.
		return nil, false
	}
	for _, scene := range spec.Scenes {
		for _, layer := range scene.Layers {
			if layer.Disabled {
				continue
			}
			switch layer.Type {
			case "crop", "resize", "rotate", "hflip", "vflip", "mask", "mosaic", "blur", "video":
				return nil, false
			case "image":
				if layer.FullFrame {
					return nil, false
				}
			}
		}
	}
	return filter.DetectionMasks(scratch, spec, inputW, inputH, width, height)
}

// SignDetectionSample is called after the selected image decoded. The token
// refers to that exact stream, current generation and final pixel bounds.
func (g *Gateway) SignDetectionSample(stream string, sub media.Subscriber, frame media.PSFrame, width, height int) (string, error) {
	if Lite || g == nil || frame.Unit == nil || !frame.Unit.IsVideo() || !frame.Random || frame.Unit.Placeholder || width < 2 || height < 2 || width > 8192 || height > 8192 {
		return "", ErrDetectionSample
	}
	sourceID, filterID, ok := detectionStream(stream)
	if !ok {
		return "", ErrDetectionSample
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	in, v := g.detectionVariant(sourceID, filterID)
	if v == nil || !sub.BelongsTo(v.output) {
		return "", ErrDetectionSample
	}
	generation := detectionCurrent(in, v)
	now := time.Now()
	captured := frame.Unit.Received
	if generation.boundary.IsZero() || captured.Before(generation.boundary) || now.Sub(captured) >= detectionSampleTTL || frame.Generation() != generation.output {
		return "", ErrDetectionSample
	}
	// The decoded size verifies the mask projection performed against the
	// branch, including any final resizing of the camera image.
	inputW, inputH := in.source.VideoSize()
	var scratch [32]image.Rectangle
	if _, supported := detectionMasks(scratch[:0], v.applied, inputW, inputH, width, height); !supported || detectionCurrent(in, v) != generation {
		return "", ErrDetectionSample
	}
	state := v.previewDetections
	if state == nil {
		state = new(previewDetectionState)
		v.previewDetections = state
	} else if now.Sub(state.lastSample) < time.Second {
		return "", ErrDetectionRate
	} else if state.sample.pending(generation, now) {
		return "", ErrDetectionRate
	}
	var random [16]byte
	_, _ = rand.Read(random[:]) // crypto/rand.Read is infallible on supported Go versions.
	token := hex.EncodeToString(random[:])
	state.sample = detectionSample{token, captured, width, height, inputW, inputH, generation}
	state.lastSample = now
	return token, nil
}

func (g *Gateway) detectionVariant(source, filter string) (*input, *variant) {
	in := g.inputs[source]
	if in != nil && !in.cfg.Disabled && in.composite == nil && in.ctx.Err() == nil {
		if v := in.variants[filter]; v != nil && v.ctx.Err() == nil {
			return in, v
		}
	}
	return nil, nil
}

func validPreviewBox(box DetectionPreviewBox, width, height int) bool {
	return box.X >= 0 && box.Y >= 0 && box.Width >= 2 && box.Height >= 2 && box.Width <= width-box.X && box.Height <= height-box.Y &&
		(box.TrackID == "" || config.ValidAppearanceToken(box.TrackID, 64))
}

func (g *Gateway) UpdatePreviewDetections(sourceID, filterID, token string, ttlSeconds int, boxes []DetectionPreviewBox) error {
	if Lite || g == nil {
		return ErrDetectionSample
	}
	if !config.ValidAccountID(sourceID) || !config.ValidAccountID(filterID) || len(token) != 32 || strings.Trim(token, "0123456789abcdef") != "" ||
		ttlSeconds < 1 || ttlSeconds > 60 || boxes == nil || len(boxes) > MaxDetectionBoxes {
		return ErrInvalidDetections
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	in, v := g.detectionVariant(sourceID, filterID)
	if v == nil || v.previewDetections == nil {
		return ErrDetectionSample
	}
	state := v.previewDetections
	sample := state.sample
	now := time.Now()
	if token != sample.token || !sample.pending(detectionCurrent(in, v), now) {
		return ErrDetectionSample
	}
	inputW, inputH := in.source.VideoSize()
	if inputW != sample.inputW || inputH != sample.inputH {
		return ErrDetectionSample
	}
	var scratch [32]image.Rectangle
	masks, supported := detectionMasks(scratch[:0], v.applied, inputW, inputH, sample.width, sample.height)
	if !supported || detectionCurrent(in, v) != sample.generation {
		return ErrDetectionSample
	}
	for i, box := range boxes {
		if !validPreviewBox(box, sample.width, sample.height) {
			return ErrInvalidDetections
		}
		for _, prior := range boxes[:i] {
			if box.TrackID != "" && box.TrackID == prior.TrackID {
				return ErrInvalidDetections
			}
		}
	}
	state.sample = detectionSample{}
	state.generation = sample.generation
	state.expires = now.Add(time.Duration(ttlSeconds) * time.Second)
	state.inputW, state.inputH = inputW, inputH
	state.boxes = state.boxes[:0]
	w, h := float64(sample.width), float64(sample.height)
boxesLoop:
	for _, box := range boxes {
		bounds := image.Rect(box.X, box.Y, box.X+box.Width, box.Y+box.Height)
		for _, mask := range masks {
			if bounds.Overlaps(mask) {
				continue boxesLoop
			}
		}
		state.boxes = append(state.boxes, PreviewDetectionBox{float64(box.X) / w, float64(box.Y) / h, float64(box.Width) / w, float64(box.Height) / h, box.TrackID})
	}
	return nil
}

func (g *Gateway) PreviewDetections(stream string) PreviewDetections {
	result := PreviewDetections{Stream: stream, State: "unavailable", Reason: "not_supported", Boxes: []PreviewDetectionBox{}}
	sourceID, filterID, ok := detectionStream(stream)
	if Lite || g == nil || !ok {
		return result
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	in, v := g.detectionVariant(sourceID, filterID)
	if v == nil {
		return result
	}
	generation := detectionCurrent(in, v)
	if generation.boundary.IsZero() || !v.output.Active() {
		result.Reason = "waiting_video"
		return result
	}
	if activity, _, _ := v.processing.Activity(); activity != "encoding" {
		result.Reason = "waiting_video"
		if activity == "standby" {
			result.Reason = "standby"
		}
		return result
	}
	inputW, inputH := in.source.VideoSize()
	var scratch [32]image.Rectangle
	if _, supported := detectionMasks(scratch[:0], v.applied, inputW, inputH, 0, 0); !supported {
		result.Reason = "geometry"
		return result
	}
	if detectionCurrent(in, v) != generation {
		result.Reason = "waiting_video"
		return result
	}
	result.State, result.Reason = "empty", ""
	result.Generation = strconv.FormatUint(in.source.Generation, 36) + "." + strconv.FormatInt(generation.boundary.UnixNano(), 36) + "." + strconv.FormatUint(uint64(generation.output), 36)
	if state := v.previewDetections; state != nil && state.generation == generation && state.inputW == inputW && state.inputH == inputH && time.Now().Before(state.expires) {
		if len(state.boxes) > 0 {
			result.State = "ready"
			result.Boxes = append(result.Boxes, state.boxes...)
		}
		result.ExpiresMS = max(1, time.Until(state.expires).Milliseconds())
	}
	return result
}
