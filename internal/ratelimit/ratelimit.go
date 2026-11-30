// Package ratelimit implements per-principal token buckets (spec §8).
//
// State lives only in memory: a deliberate simplification. In a
// multi-instance deployment each instance counts separately.
package ratelimit

import (
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Rate is N events per Per.
type Rate struct {
	N   int
	Per time.Duration
}

var units = map[string]time.Duration{"s": time.Second, "min": time.Minute}

// ParseRate parses "30/min" or "5/s".
func ParseRate(s string) (Rate, error) {
	n, unit, ok := strings.Cut(s, "/")
	per, known := units[unit]
	count, err := strconv.Atoi(n)
	if !ok || !known || err != nil || count < 1 {
		return Rate{}, errors.New(`rate must look like "30/min" or "5/s"`)
	}
	return Rate{N: count, Per: per}, nil
}

// Bucket is a token bucket holding up to N tokens, refilled at N per Per.
// A nil *Bucket means no limit.
type Bucket struct {
	mu     sync.Mutex
	rate   Rate
	tokens float64
	last   time.Time
}

// NewBucket returns a full bucket, or nil (no limit) for a zero Rate.
func NewBucket(r Rate) *Bucket {
	if r.N <= 0 || r.Per <= 0 {
		return nil
	}
	return &Bucket{rate: r, tokens: float64(r.N)}
}

// Allow takes one token at time now and reports whether one was available.
func (b *Bucket) Allow(now time.Time) bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.last.IsZero() {
		b.last = now
	}
	if now.After(b.last) {
		b.tokens = min(b.tokens+float64(b.rate.N)*float64(now.Sub(b.last))/float64(b.rate.Per), float64(b.rate.N))
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}
