package editor

import (
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	loginFailureWindow = time.Minute
	loginFailureLimit  = 8
	loginCooldown      = 30 * time.Second
	maxLoginSources    = 1024
	loginSweepInterval = 15 * time.Second
)

type loginFailures struct {
	windowStarted time.Time
	blockedUntil  time.Time
	count         int
}

type loginLimiter struct {
	mu        sync.Mutex
	now       func() time.Time
	failures  map[string]loginFailures
	overflow  loginFailures
	lastSweep time.Time
}

func newLoginLimiter() *loginLimiter {
	return &loginLimiter{now: time.Now, failures: make(map[string]loginFailures)}
}

func (l *loginLimiter) remaining(source string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.expire(now)
	entry, found := l.entry(source)
	if !found || entry.blockedUntil.IsZero() {
		return 0
	}
	if now.Before(entry.blockedUntil) {
		return entry.blockedUntil.Sub(now)
	}
	return 0
}

func (l *loginLimiter) fail(source string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.expire(now)
	entry, found := l.entry(source)
	if found && now.Before(entry.blockedUntil) {
		return entry.blockedUntil.Sub(now)
	}
	if !found || !entry.blockedUntil.IsZero() || now.Sub(entry.windowStarted) >= loginFailureWindow {
		entry = loginFailures{windowStarted: now}
	}
	entry.count++
	if entry.count >= loginFailureLimit {
		entry.blockedUntil = now.Add(loginCooldown)
	}
	l.store(source, entry)
	if now.Before(entry.blockedUntil) {
		return entry.blockedUntil.Sub(now)
	}
	return 0
}

func (l *loginLimiter) success(source string) {
	l.mu.Lock()
	if _, found := l.failures[source]; found {
		delete(l.failures, source)
	} else {
		// Sources beyond the bounded map share one conservative overflow
		// bucket. A valid login from that bucket clears its aggregate failures.
		l.overflow = loginFailures{}
	}
	l.mu.Unlock()
}

func (l *loginLimiter) expire(now time.Time) {
	if !l.lastSweep.IsZero() && now.Sub(l.lastSweep) < loginSweepInterval {
		return
	}
	l.lastSweep = now
	for source, entry := range l.failures {
		if !entry.blockedUntil.IsZero() && !now.Before(entry.blockedUntil) ||
			entry.blockedUntil.IsZero() && now.Sub(entry.windowStarted) >= loginFailureWindow {
			delete(l.failures, source)
		}
	}
	if !l.overflow.blockedUntil.IsZero() && !now.Before(l.overflow.blockedUntil) ||
		l.overflow.blockedUntil.IsZero() && !l.overflow.windowStarted.IsZero() && now.Sub(l.overflow.windowStarted) >= loginFailureWindow {
		l.overflow = loginFailures{}
	}
}

func (l *loginLimiter) entry(source string) (loginFailures, bool) {
	if entry, ok := l.failures[source]; ok {
		return entry, true
	}
	if len(l.failures) >= maxLoginSources {
		return l.overflow, !l.overflow.windowStarted.IsZero()
	}
	return loginFailures{}, false
}

func (l *loginLimiter) store(source string, entry loginFailures) {
	if _, ok := l.failures[source]; ok || len(l.failures) < maxLoginSources {
		l.failures[source] = entry
		return
	}
	l.overflow = entry
}

func writeLoginRateLimit(w http.ResponseWriter, remaining time.Duration) {
	seconds := int((remaining + time.Second - 1) / time.Second)
	if seconds < 1 {
		seconds = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(seconds))
	fail(w, http.StatusTooManyRequests, "登录尝试过多，请稍后再试")
}

func loginSource(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}
