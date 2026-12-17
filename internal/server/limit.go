package server

import (
	"strconv"
	"sync"
	"time"
)

// Limiter is a token bucket per key plus a daily cap, in memory. Bellwether runs as one
// replica (the GPU is the bottleneck, not the service), so this is the whole picture.
type Limiter struct {
	burst   float64
	every   time.Duration
	daily   int
	mu      sync.Mutex
	buckets map[string]*bucket
	now     func() time.Time
	lastGC  time.Time
}

type bucket struct {
	tokens float64
	at     time.Time
	day    string
	count  int
}

// NewLimiter allows burst requests at once, one more each every, and at most daily a day.
func NewLimiter(burst int, every time.Duration, daily int) *Limiter {
	return &Limiter{burst: float64(burst), every: every, daily: daily, buckets: map[string]*bucket{}, now: time.Now}
}

// Allow takes a token for key. When refused, it returns the seconds to wait, for Retry-After.
func (l *Limiter) Allow(key string) (bool, string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	day := now.UTC().Format("2006-01-02")
	if now.Sub(l.lastGC) > time.Hour {
		for k, b := range l.buckets {
			if now.Sub(b.at) > 24*time.Hour {
				delete(l.buckets, k)
			}
		}
		l.lastGC = now
	}
	b, ok := l.buckets[key]
	if !ok {
		b = &bucket{tokens: l.burst, at: now, day: day}
		l.buckets[key] = b
	}
	b.tokens = min(l.burst, b.tokens+now.Sub(b.at).Seconds()/l.every.Seconds())
	b.at = now
	if b.day != day {
		b.day, b.count = day, 0
	}
	if b.count >= l.daily {
		return false, "3600"
	}
	if b.tokens < 1 {
		wait := (1 - b.tokens) * l.every.Seconds()
		return false, strconv.Itoa(int(wait) + 1)
	}
	b.tokens--
	b.count++
	return true, ""
}
