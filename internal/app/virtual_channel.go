package app

import (
	"fmt"
	"reflect"

	"streambridge/internal/config"
	"streambridge/internal/media"
	"streambridge/internal/status"
)

func requiresVirtualRecordingRestart(old, next config.Source) bool {
	if old.Disabled || next.Disabled {
		return false
	}
	for _, previous := range old.VirtualChannels {
		if previous.Disabled || !previous.Recording.Enabled() {
			continue
		}
		for _, channel := range next.VirtualChannels {
			if channel.ID == previous.ID && !channel.Disabled && channel.Recording.Enabled() &&
				(channel.Recording != previous.Recording || !reflect.DeepEqual(inputSettings(old), inputSettings(next))) {
				return true
			}
		}
	}
	return false
}

func virtualSourceSnapshot(v *variant) func() status.Source {
	return func() status.Source {
		snapshot := status.Source{State: "idle", LastFrameSeconds: -1}
		if v == nil {
			snapshot.State = "disabled"
			return snapshot
		}
		if v.output.Active() {
			snapshot.State = "waiting_keyframe"
			if pts, ok := v.output.LastPTS(); ok {
				snapshot.State = "streaming"
				snapshot.PTS90k = pts
			}
		}
		return snapshot
	}
}

func virtualChannelSpec(sourceID string, channel config.VirtualChannel, base config.Filter) (config.Filter, error) {
	spec := channel.FilterSpec(sourceID, base)
	if err := config.ValidateFilter(spec); err != nil {
		return config.Filter{}, fmt.Errorf("virtual channel %q: %w", channel.ID, err)
	}
	return spec, nil
}

func virtualChannelSubscriber(v *variant, units, start bool) (media.Subscriber, bool) {
	if v == nil || v.output == nil || v.ctx == nil || v.ctx.Err() != nil {
		return media.Subscriber{}, false
	}
	if units {
		return v.output.SubscribeUnits(v.ctx)
	}
	sub, ok := v.output.Reserve(v.ctx)
	if ok && start {
		sub.Start()
	}
	return sub, ok
}
