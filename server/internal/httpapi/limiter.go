package httpapi

import (
	"sync"
	"time"
)

// limiter is a token bucket per key (usually a client address). Idle
// buckets are dropped, and the number of keys is capped so a flood of
// addresses can't exhaust memory.
type limiter struct {
	mu        sync.Mutex
	rate      float64 // tokens per second
	burst     float64
	maxKeys   int
	now       func() time.Time
	buckets   map[string]*bucket
	nextSweep time.Time
}

type bucket struct {
	tokens float64
	last   time.Time
}

func newLimiter(perSecond float64, burst int, now func() time.Time) *limiter {
	return &limiter{
		rate:    perSecond,
		burst:   float64(burst),
		maxKeys: 100_000,
		now:     now,
		buckets: map[string]*bucket{},
	}
}

// get returns the refilled bucket for key, or nil when the key table is
// full. Must be called with mu held.
func (l *limiter) get(key string) *bucket {
	now := l.now()
	if now.After(l.nextSweep) {
		l.sweep(now)
		l.nextSweep = now.Add(time.Minute)
	}
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.maxKeys {
			return nil
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
		return b
	}
	if elapsed := now.Sub(b.last).Seconds(); elapsed > 0 {
		b.tokens = min(l.burst, b.tokens+elapsed*l.rate)
		b.last = now
	}
	return b
}

// sweep drops buckets that have refilled completely; they hold no state.
func (l *limiter) sweep(now time.Time) {
	for k, b := range l.buckets {
		if b.tokens+now.Sub(b.last).Seconds()*l.rate >= l.burst {
			delete(l.buckets, k)
		}
	}
}

// Allow takes one token for key and reports whether there was one.
func (l *limiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.get(key)
	if b == nil || b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// Ok reports whether key has a token left without taking it.
func (l *limiter) Ok(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.get(key)
	return b != nil && b.tokens >= 1
}

// Take uses up one token for key, e.g. after a failed sign-in.
func (l *limiter) Take(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b := l.get(key); b != nil {
		b.tokens = max(0, b.tokens-1)
	}
}
