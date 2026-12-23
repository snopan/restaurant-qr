package relay

import (
	"slices"
	"time"
)

// limiter allows n events per key in any window; the caller holds the
// relay's lock.
type limiter struct {
	n      int
	window time.Duration
	seen   map[string][]time.Time
}

func newLimiter(n int, window time.Duration) *limiter {
	return &limiter{n: n, window: window, seen: map[string][]time.Time{}}
}

// allow records an event for key if it is within the limit.
func (l *limiter) allow(key string, now time.Time) bool {
	recent := l.prune(key, now)
	if len(recent) >= l.n {
		return false
	}
	l.seen[key] = append(recent, now)
	return true
}

func (l *limiter) prune(key string, now time.Time) []time.Time {
	times := l.seen[key]
	i := slices.IndexFunc(times, func(t time.Time) bool { return now.Sub(t) < l.window })
	if i < 0 {
		return times[:0]
	}
	return times[i:]
}

func (l *limiter) sweep(now time.Time) {
	for key := range l.seen {
		if recent := l.prune(key, now); len(recent) == 0 {
			delete(l.seen, key)
		} else {
			l.seen[key] = recent
		}
	}
}
