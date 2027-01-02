//go:build lite || liteweb

package app

import (
	"time"

	"streambridge/internal/config"
	"streambridge/internal/enhance"
)

func (*Gateway) syncEnhancementEnvironment(*variant, *config.Enhancement) {}

func (*Gateway) QualityAlert(string, string, time.Time) enhance.QualityAlert {
	return enhance.QualityAlert{}
}

type enhancementBaselineStore struct{}

func (*enhancementBaselineStore) init()                                  {}
func (*enhancementBaselineStore) close()                                 {}
func (*variant) setEnhancementStorage(*enhancementBaselineStore, string) {}
