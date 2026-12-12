package auth

import (
	"sync"
	"time"
)

// Limiter throttles failed logins per key (an IP or a login name).
type Limiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	fails  map[string][]time.Time
}

// NewLimiter allows max failures per key within window.
func NewLimiter(max int, window time.Duration) *Limiter {
	return &Limiter{max: max, window: window, fails: map[string][]time.Time{}}
}

func (l *Limiter) prune(key string, now time.Time) []time.Time {
	list := l.fails[key]
	i := 0
	for i < len(list) && now.Sub(list[i]) > l.window {
		i++
	}
	list = list[i:]
	if len(list) == 0 {
		delete(l.fails, key)
	} else {
		l.fails[key] = list
	}
	return list
}

// Blocked reports whether key is over the limit, and for how long.
func (l *Limiter) Blocked(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	list := l.prune(key, now)
	if len(list) < l.max {
		return false, 0
	}
	return true, l.window - now.Sub(list[0])
}

// Fail records a failure for key.
func (l *Limiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.fails[key] = append(l.prune(key, now), now)
	if len(l.fails) > 100_000 { // memory guard against key flooding
		// Forget what expired, then keys not (yet) blocked; never the
		// blocked ones, or a flood of names would free the one under attack.
		for k := range l.fails {
			l.prune(k, now)
		}
		for k, list := range l.fails {
			if len(l.fails) <= 50_000 {
				break
			}
			if len(list) < l.max {
				delete(l.fails, k)
			}
		}
	}
}

// Reset clears key after a success.
func (l *Limiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.fails, key)
}
