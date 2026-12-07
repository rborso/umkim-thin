package main

import (
	"sync"
	"time"
)

// newRecoveryLimiter returns a per-key token bucket with bounded memory.
func newRecoveryLimiter() func(string) bool {
	const (
		capacity = 8
		refill   = 1
		window   = 5 * time.Minute
		maxKeys  = 4096
	)
	type bucket struct {
		mu     sync.Mutex
		tokens float64
		last   time.Time
	}
	var mu sync.Mutex
	buckets := make(map[string]*bucket)
	lastSweep := time.Now()
	return func(key string) bool {
		mu.Lock()
		if now := time.Now(); now.Sub(lastSweep) > window {
			for k, b := range buckets {
				b.mu.Lock()
				expired := now.Sub(b.last) > window
				b.mu.Unlock()
				if expired {
					delete(buckets, k)
				}
			}
			lastSweep = now
		}
		b, ok := buckets[key]
		if !ok {
			if len(buckets) >= maxKeys {
				mu.Unlock()
				return false
			}
			b = &bucket{tokens: capacity, last: time.Now()}
			buckets[key] = b
		}
		mu.Unlock()
		b.mu.Lock()
		defer b.mu.Unlock()
		now := time.Now()
		b.tokens += now.Sub(b.last).Minutes() * refill
		if b.tokens > capacity {
			b.tokens = capacity
		}
		b.last = now
		if b.tokens < 1 {
			return false
		}
		b.tokens--
		return true
	}
}
