package web

import (
	"sync"
	"time"
)

// limiter throttles sign-in requests: one per Telegram ID per minute, and at most
// globalPerMinute overall, so the form cannot be used to flood admins with DMs or to spend
// the bot's Telegram rate limit.
type limiter struct {
	mu     sync.Mutex
	now    func() time.Time
	perID  map[int64]time.Time
	window time.Time
	count  int
}

const (
	perIDCooldown   = time.Minute
	globalPerMinute = 10
)

func newLimiter(now func() time.Time) *limiter {
	return &limiter{now: now, perID: map[int64]time.Time{}}
}

func (l *limiter) allow(id int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	t := l.now()
	if t.Sub(l.window) >= time.Minute {
		l.window, l.count = t, 0
		for k, at := range l.perID {
			if t.Sub(at) >= perIDCooldown {
				delete(l.perID, k)
			}
		}
	}
	if at, ok := l.perID[id]; ok && t.Sub(at) < perIDCooldown {
		return false
	}
	if l.count >= globalPerMinute {
		return false
	}
	l.perID[id] = t
	l.count++
	return true
}
