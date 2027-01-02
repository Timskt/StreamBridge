//go:build !lite && !liteweb

package filter

import (
	"reflect"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

// AfterVideo describes the graph after a finite activation has passed through
// its first camera frame. It keeps the immutable plan intact. A subsequent
// edit of the asset takes effect on the next activation.
func (p *Processing) AfterVideo(spec config.Filter) (config.Filter, bool) {
	if p == nil {
		return spec, false
	}
	for i, layer := range spec.Layers {
		if layer.Type != "video" || layer.Disabled || layer.VideoLoop || layer.PlaybackEpoch == 0 {
			continue
		}
		if _, completed := p.VideoProgress(layer.PlaybackEpoch); !completed {
			return spec, false
		}
		return withoutVideo(spec, i), true
	}
	return spec, false
}

func withoutVideo(spec config.Filter, i int) config.Filter {
	// There is at most one enabled video. Keep masks, animated effects and
	// any active detection boxes in order.
	layers := append([]config.FilterLayer(nil), spec.Layers[:i]...)
	spec.Layers = append(layers, spec.Layers[i+1:]...)
	if spec.DirectorAudio == "asset" || spec.DirectorAudio == "mix" {
		spec.DirectorAudio = ""
	}
	return spec
}

// CanContinueAfterVideo requires the exact render plan already in effect at
// EOF. Cancellation before EOF and all other edits use the normal restart.
func (p *Processing) CanContinueAfterVideo(active, next config.Filter, input, output *media.Fanout) bool {
	if len(active.Layers) != len(next.Layers)+1 {
		return false
	}
	resumed, completed := p.AfterVideo(active)
	if !completed || !reflect.DeepEqual(resumed, next) {
		return false
	}
	// A soundtrack on video-only input or over a muted template can introduce
	// an audio track that must disappear again. Rebuild the mux in that case.
	codec, rate, channels := input.AudioFormat()
	if sceneAudio(next) == "mute" {
		codec = ""
	}
	current, currentRate, currentChannels := output.AudioFormat()
	return current == codec && (codec == "" || currentRate == rate && currentChannels == channels)
}
