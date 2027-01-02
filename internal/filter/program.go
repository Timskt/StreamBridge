//go:build !lite && !liteweb

package filter

import (
	"context"
	"slices"
	"strings"
	"time"

	"streambridge/internal/config"
)

// ProgramLayers is the video stage of the channel's own encoder. Its
// temporary files live alongside the channel's own staged input.
type ProgramLayers struct {
	spec   config.Filter
	info   videoInfo
	assets assets
	graph  string
}

func CheckProgramLayers(spec config.Filter, channel config.VirtualSource) error {
	spec.Width, spec.Height, spec.FPS = channel.Width, channel.Height, channel.FPS
	info := videoInfo{width: channel.Width, height: channel.Height, fps: float64(channel.FPS)}
	_, err := composeLayerGraph(spec, info, "", 0, "[program]null", nil)
	return err
}

func PrepareProgramLayers(ctx context.Context, directory string, spec config.Filter, channel config.VirtualSource, phase time.Duration) (*ProgramLayers, error) {
	spec.Width, spec.Height, spec.FPS = channel.Width, channel.Height, channel.FPS
	p := &ProgramLayers{
		spec: spec, info: videoInfo{width: channel.Width, height: channel.Height, fps: float64(channel.FPS)},
		assets: assets{dir: directory},
	}
	if err := p.assets.prepareLayers(ctx, spec, false); err != nil {
		p.Close()
		return nil, err
	}
	var err error
	// A seek or temporary resume continues a layer's animation within the
	// current program. No elapsed time from a previous program is carried in.
	phase90k := phase.Microseconds() * 9 / 100
	p.graph, err = composeLayerGraph(spec, p.info, p.assets.font, phase90k, "[program]null", &p.assets)
	if err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

func (p *ProgramLayers) Animated() bool {
	return p != nil && slices.ContainsFunc(p.spec.Layers, func(layer config.FilterLayer) bool {
		return !layer.Disabled && (layer.Type == "clock" || layer.Type == "text" && layer.File != "" || layer.Keyframes != nil)
	})
}

func (p *ProgramLayers) MutesAudio() bool { return p != nil && p.spec.Mute }

func (p *ProgramLayers) AppendInputs(args []string) ([]string, int) {
	if p == nil {
		return args, 1
	}
	args, next, _ := appendLayerInputs(args, p.spec, p.info, &p.assets)
	return args, next
}

func (p *ProgramLayers) Graph(before, after []string) string {
	finish := "null"
	if len(after) > 0 {
		finish = strings.Join(after, ",")
	}
	return "[0:V:0]" + strings.Join(before, ",") + "[program];" + p.graph + ";[out]" + finish + "[final]"
}

func (p *ProgramLayers) Refresh() error {
	if p == nil {
		return nil
	}
	return p.assets.refresh()
}

func (p *ProgramLayers) Close() {
	if p != nil {
		p.assets.dir = "" // The program owner releases its complete staging directory.
		p.assets.close()
		p.assets.root = nil
	}
}
