package gateway

import (
	"sync"
	"time"
)

type bucket struct {
	tokens  float64
	updated time.Time
}

type limiter struct {
	mu          sync.Mutex
	buckets     map[string]bucket
	rate        float64
	burst       float64
	lastCleanup time.Time
}

func newLimiter(rate float64, burst int) *limiter {
	return &limiter{buckets: make(map[string]bucket), rate: rate, burst: float64(burst)}
}

func (l *limiter) allow(subject string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastCleanup) >= time.Minute {
		for key, value := range l.buckets {
			if now.Sub(value.updated) > 10*time.Minute {
				delete(l.buckets, key)
			}
		}
		l.lastCleanup = now
	}
	b, exists := l.buckets[subject]
	if !exists {
		if len(l.buckets) >= 10000 {
			return false
		}
		b = bucket{tokens: l.burst, updated: now}
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.updated).Seconds()*l.rate)
	b.updated = now
	allowed := b.tokens >= 1
	if allowed {
		b.tokens--
	}
	l.buckets[subject] = b
	return allowed
}
