// Package watchdog tracks heartbeats and alerts when a principal goes
// silent or comes back (spec §5).
//
// State lives only in memory: after a restart every principal starts its
// grace period again, and a multi-instance deployment would see each
// instance alert on its own.
package watchdog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/d0u9/bark-gate/internal/push"
)

// Target is one principal the watchdog checks.
type Target struct {
	Principal string
	Timeout   time.Duration
	Keys      []string // notify device keys, merged and deduplicated
	Set       push.Set
}

type state struct {
	Target
	last    time.Time
	lost    bool     // the state the latest alert reports, sent or not
	pending []string // alerts not yet sent, oldest first
}

// Watchdog holds heartbeat state. It is safe for concurrent use.
type Watchdog struct {
	mu      sync.Mutex
	sender  push.Sender
	targets map[string]*state
}

// New starts watching targets. Every target counts as having sent a
// heartbeat at start, so the grace period equals its timeout.
func New(targets []Target, sender push.Sender, start time.Time) *Watchdog {
	w := &Watchdog{sender: sender, targets: map[string]*state{}}
	for _, t := range targets {
		w.targets[t.Principal] = &state{Target: t, last: start}
	}
	return w
}

// Interval is how often Check should run: the smaller of 1 minute and a
// quarter of the shortest timeout.
func Interval(targets []Target) time.Duration {
	d := time.Minute
	for _, t := range targets {
		d = min(d, t.Timeout/4)
	}
	return d
}

// Beat records a heartbeat from principal at now.
func (w *Watchdog) Beat(principal string, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if s := w.targets[principal]; s != nil && now.After(s.last) {
		s.last = now
	}
}

// Check queues an alert for every state change since the last check, then
// sends each target's queued alerts in order. An alert stays queued until it
// is sent, so alerts are delayed by an upstream outage but never lost, even
// if the state changes back meanwhile. An alert that reached only some device
// keys counts as sent, so the others are not alerted again; it is still
// reported. The returned error names the principals whose alerts failed.
func (w *Watchdog) Check(ctx context.Context, now time.Time) error {
	type job struct {
		s      *state
		alerts []string
	}
	var jobs []job
	w.mu.Lock()
	for _, s := range w.targets {
		if silent := now.Sub(s.last) > s.Timeout; silent != s.lost {
			word := "restored"
			if silent {
				word = "lost"
			}
			s.lost = silent
			s.pending = append(s.pending,
				fmt.Sprintf("%s: heartbeat %s, last seen %s", s.Principal, word, s.last.UTC().Format(time.RFC3339)))
		}
		if len(s.pending) > 0 {
			jobs = append(jobs, job{s, slices.Clone(s.pending)})
		}
	}
	w.mu.Unlock()

	// Send without the lock, so heartbeats are not blocked by a slow upstream.
	// Only Check changes pending; it must not run concurrently with itself.
	var errs []error
	for _, j := range jobs {
		for _, text := range j.alerts {
			err := w.sender.Send(ctx, j.s.Keys, push.Message{Body: text, Set: j.s.Set})
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: alert failed: %w", j.s.Principal, err))
			}
			if err != nil && !errors.Is(err, push.ErrPartial) {
				break // keep this and later alerts queued, in order
			}
			w.mu.Lock()
			j.s.pending = j.s.pending[1:]
			w.mu.Unlock()
		}
	}
	return errors.Join(errs...)
}
