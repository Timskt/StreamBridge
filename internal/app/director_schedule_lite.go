//go:build lite || liteweb

package app

import "time"

func (*Gateway) syncScheduledScenes(time.Time) {}
