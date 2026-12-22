//go:build lite || liteweb

package composite

import (
	"context"
	"errors"

	"streambridge/internal/config"
	"streambridge/internal/filter"
	"streambridge/internal/media"
)

func Check() error {
	return errors.New("composite sources require the standard edition of StreamBridge")
}

func (*Source) Run(context.Context, config.Composite, map[string]*media.Fanout, *filter.Limiter) {}
