package source

import (
	"context"
	"math/rand/v2"
	"time"
)

type Backoff struct {
	min time.Duration
	max time.Duration
}

func newBackoff(minimum, maximum time.Duration) *Backoff {
	if minimum <= 0 {
		minimum = 2 * time.Second
	}
	if maximum < minimum {
		maximum = minimum
	}
	return &Backoff{min: minimum, max: maximum}
}

func (b *Backoff) Wait(ctx context.Context, attempt int) error {
	delay := b.min
	for i := 0; i < attempt && delay < b.max; i++ {
		delay *= 2
		if delay > b.max {
			delay = b.max
		}
	}
	jitter := time.Duration(rand.Int64N(int64(delay/5 + 1)))
	timer := time.NewTimer(delay - delay/10 + jitter)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
