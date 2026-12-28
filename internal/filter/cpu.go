package filter

import (
	"context"
	"log/slog"
	"time"
)

// Cumulative system-wide counters in the platform's native time units.
type cpuTimes struct {
	total uint64
	idle  uint64
}

func (current cpuTimes) usageSince(previous cpuTimes) (int, bool) {
	if previous.total == 0 || current.total <= previous.total || current.idle < previous.idle {
		return 0, false
	}
	total := current.total - previous.total
	idle := current.idle - previous.idle
	if idle > total || total > ^uint64(0)/100 {
		return 0, false
	}
	return int((total - idle) * 100 / total), true
}

// WatchCPU runs in one goroutine owned by the gateway. Until the first
// complete interval, only the normal concurrency limit applies.
func (l *Limiter) WatchCPU(ctx context.Context, percent int) {
	if l == nil || percent <= 0 || percent > 100 || !CPUSupported() || ctx.Err() != nil {
		return
	}
	l.watchCPU(ctx, percent, readCPUTimes)
}

func (l *Limiter) watchCPU(ctx context.Context, percent int, read func() cpuTimes) {
	defer l.updateCPU(0, 0)
	previous := read()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			current := read()
			usage, ok := current.usageSince(previous)
			previous = current
			if !ok {
				// A missing counter or one backwards jump should not cause
				// a burst of new workers. Persistent failure must not starve them.
				failures++
				if failures == 3 {
					l.updateCPU(0, 0)
					slog.Warn("CPU sampling unavailable, using worker count alone")
				}
				continue
			}
			if failures >= 3 {
				slog.Info("CPU sampling resumed")
			}
			failures = 0
			l.updateCPU(percent, usage)
		}
	}
}

func (l *Limiter) updateCPU(limit, usage int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.cpuPercent = usage
	if limit > 0 && usage >= limit {
		l.cpuBusy = true
		l.yieldPreview()
	} else if l.cpuBusy && (limit == 0 || usage <= max(0, limit-5)) {
		l.cpuBusy = false
		l.admitWaiting()
	}
}
