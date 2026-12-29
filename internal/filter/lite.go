//go:build lite || liteweb

package filter

import (
	"context"
	"errors"
	"image"

	"streambridge/internal/config"
	"streambridge/internal/media"
)

func Check(config.Filter) error {
	return errors.New("video filters require the standard edition of StreamBridge")
}

func DetectionMasks([]image.Rectangle, config.Filter, int, int, int, int) ([]image.Rectangle, bool) {
	return nil, false
}

func Run(context.Context, config.Filter, *media.Fanout, *media.Fanout) {}

func RunLimited(context.Context, config.Filter, *media.Fanout, *media.Fanout, *Limiter) {}
func RunLimitedWithClock(context.Context, config.Filter, *media.Fanout, *media.Fanout, *Limiter, *AnimationClock) {
}

type Processing struct{}

func (*Processing) Snapshot() ProcessingStatus { return ProcessingStatus{State: "idle"} }

func (*Processing) RunLimitedWithClock(context.Context, config.Filter, *media.Fanout, *media.Fanout, *Limiter, *AnimationClock) {
}

func (*Processing) Activity() (string, float64) { return "", 0 }
