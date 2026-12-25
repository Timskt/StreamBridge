package app

import (
	"fmt"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func virtualChannelSpec(sourceID string, channel config.VirtualChannel, base config.Filter) (config.Filter, error) {
	base.ID = fmt.Sprintf("virtual-%s-%s", sourceID, channel.ID)
	if err := config.ValidateFilter(base); err != nil {
		return config.Filter{}, fmt.Errorf("virtual channel %q base filter: %w", channel.ID, err)
	}
	base.Layers = append([]config.FilterLayer{{Type: "crop", X: channel.X, Y: channel.Y, Width: channel.Width, Height: channel.Height}}, base.Layers...)
	if channel.OutputWidth != 0 {
		base.Width = channel.OutputWidth
	}
	if channel.OutputHeight != 0 {
		base.Height = channel.OutputHeight
	}
	if err := config.ValidateFilter(base); err != nil {
		return config.Filter{}, fmt.Errorf("virtual channel %q: %w", channel.ID, err)
	}
	return base, nil
}

func virtualChannelSourceID(sourceID, channelID string) string {
	return sourceID + "#" + channelID
}

func virtualChannelSubscriber(v *variant, units bool) (media.Subscriber, bool) {
	if v == nil || v.output == nil || v.ctx == nil || v.ctx.Err() != nil {
		return media.Subscriber{}, false
	}
	if units {
		return v.output.SubscribeUnits(v.ctx)
	}
	sub, ok := v.output.Reserve(v.ctx)
	if ok {
		sub.Start()
	}
	return sub, ok
}
