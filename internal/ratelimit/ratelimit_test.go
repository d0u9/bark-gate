package ratelimit

import (
	"testing"
	"time"
)

func TestParseRate(t *testing.T) {
	for in, want := range map[string]Rate{
		"30/min": {30, time.Minute}, "5/s": {5, time.Second},
	} {
		if got, err := ParseRate(in); err != nil || got != want {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	for _, in := range []string{"", "30", "0/min", "-1/s", "x/s", "5/h", "5/", "/s", "5/min/s"} {
		if _, err := ParseRate(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
}

func TestBucket(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	b := NewBucket(Rate{N: 2, Per: time.Minute})
	steps := []struct {
		at   time.Duration
		want bool
	}{
		{0, true}, {0, true}, {0, false}, // burst of N
		{29 * time.Second, false}, // 0.97 tokens
		{30 * time.Second, true},  // 1 token
		{30 * time.Second, false}, // spent
		{10 * time.Minute, true},  // refilled, capped at N
		{10 * time.Minute, true},
		{10 * time.Minute, false},
		{9 * time.Minute, false}, // clock going back adds nothing
	}
	for i, s := range steps {
		if got := b.Allow(t0.Add(s.at)); got != s.want {
			t.Errorf("step %d at %v: got %v", i, s.at, got)
		}
	}
}

func TestNilBucketUnlimited(t *testing.T) {
	var b *Bucket
	if !b.Allow(time.Time{}) {
		t.Fatal("nil bucket denied")
	}
	// A zero Rate means no limit, not a bucket that divides by zero.
	if NewBucket(Rate{}) != nil || NewBucket(Rate{N: 1}) != nil {
		t.Fatal("zero Rate gave a bucket")
	}
}
