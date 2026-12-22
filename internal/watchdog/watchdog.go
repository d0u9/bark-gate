// Package watchdog tracks heartbeats and alerts when a principal goes
// silent or comes back (spec §5).
//
// State lives in memory and, when a state file is configured, is saved
// there so that a principal lost before a restart is still lost after it.
// A multi-instance deployment would see each instance alert on its own.
package watchdog

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/d0u9/bark-gate/internal/push"
)

// Target is one principal the watchdog checks.
type Target struct {
	Principal                string
	Timeout                  time.Duration
	Audiences                []string        // notify audience names, for the log
	Deliveries               []push.Delivery // notify device keys, merged and deduplicated
	Set                      push.Set
	LostTitle, RestoredTitle string // optional alert titles
}

// Options configure a Watchdog.
type Options struct {
	Logger    *slog.Logger // nil discards
	StateFile string       // empty keeps state only in memory
}

// alert is one state change to report. It is also the saved form of a
// queued alert.
type alert struct {
	Lost     bool      `json:"lost"`
	LastSeen time.Time `json:"last_seen"`
	failed   bool      // an earlier send failed; logged once
}

func (a alert) word() string {
	if a.Lost {
		return "lost"
	}
	return "restored"
}

// lastSeen is the last heartbeat as alerts and logs show it.
func (a alert) lastSeen() string { return a.LastSeen.UTC().Format(time.RFC3339) }

type state struct {
	Target
	last    time.Time
	lost    bool    // the state the latest alert reports, sent or not
	pending []alert // alerts not yet sent, oldest first
}

func (s *state) text(a alert) string {
	return fmt.Sprintf("%s: heartbeat %s, last seen %s", s.Principal, a.word(), a.lastSeen())
}

func (s *state) message(a alert) push.Message {
	title := s.RestoredTitle
	if a.Lost {
		title = s.LostTitle
	}
	body := s.text(a)
	if title != "" {
		body = fmt.Sprintf("Timeout: %s\nLast heartbeat: %s", s.Timeout, a.lastSeen())
	}
	return push.Message{Title: title, Body: body, Set: s.Set}
}

// Watchdog holds heartbeat state. It is safe for concurrent use.
type Watchdog struct {
	mu      sync.Mutex
	sender  push.Sender
	log     *slog.Logger
	file    string
	start   time.Time
	targets map[string]*state
	dirty   bool // state changed since the last save
}

// New starts watching targets. Every target counts as having sent a
// heartbeat at start, so the grace period equals its timeout; a target the
// state file records as lost stays lost until its next heartbeat. The only
// errors are those of CheckStateFile.
func New(targets []Target, sender push.Sender, start time.Time, opt Options) (*Watchdog, error) {
	w := &Watchdog{sender: sender, log: opt.Logger, file: opt.StateFile, start: start, targets: map[string]*state{}}
	if w.log == nil {
		w.log = slog.New(slog.DiscardHandler)
	}
	for _, t := range targets {
		w.targets[t.Principal] = &state{Target: t, last: start}
	}
	if w.file == "" {
		return w, nil
	}
	saved, err := openState(w.file, w.log)
	if err != nil {
		return nil, err
	}
	w.restore(saved)
	w.dirty = true // the first check drops removed principals from the file
	return w, nil
}

// restore applies saved state; principals no longer configured are dropped.
func (w *Watchdog) restore(saved map[string]record) {
	for name, r := range saved {
		s := w.targets[name]
		if s == nil {
			continue
		}
		if r.Lost {
			s.lost, s.last = true, r.LastSeen
		}
		for _, a := range r.Pending {
			a.failed = true // delayed by the restart; its success is logged
			s.pending = append(s.pending, a)
		}
	}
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

// Check queues an alert for every state change since the last check, sends
// each target's queued alerts in order, then saves the state if it changed.
// An alert stays queued until it is sent, so alerts are delayed by an
// upstream outage but never lost, even if the state changes back meanwhile.
// An alert that reached only some device keys counts as sent, so the others
// are not alerted again. Every change and failure is logged.
func (w *Watchdog) Check(ctx context.Context, now time.Time) {
	// Send without the lock, so heartbeats are not blocked by a slow upstream.
	// Only Check changes pending; it must not run concurrently with itself.
	for _, s := range w.queue(now) {
		w.send(ctx, s)
	}
	w.save()
}

// queue records state changes and returns the targets with alerts to send.
func (w *Watchdog) queue(now time.Time) []*state {
	w.mu.Lock()
	defer w.mu.Unlock()
	var jobs []*state
	for _, s := range w.targets {
		// A target lost before the restart needs a heartbeat since then to
		// recover, even if a longer timeout now covers its last one.
		silent := now.Sub(s.last) > s.Timeout || (s.lost && s.last.Before(w.start))
		if silent != s.lost {
			a := alert{Lost: silent, LastSeen: s.last}
			s.lost = silent
			s.pending = append(s.pending, a)
			w.dirty = true
			if a.Lost {
				w.log.Info("heartbeat lost", w.attrs(s, a)...)
			} else {
				w.log.Info("heartbeat restored", w.attrs(s, a)...)
			}
		}
		if len(s.pending) > 0 {
			jobs = append(jobs, s)
		}
	}
	return jobs
}

// send sends s's queued alerts in order, stopping at the first failure.
func (w *Watchdog) send(ctx context.Context, s *state) {
	w.mu.Lock()
	alerts := slices.Clone(s.pending)
	w.mu.Unlock()
	for _, a := range alerts {
		err := push.SendDeliveries(ctx, w.sender, s.Deliveries, s.message(a))
		partial := errors.Is(err, push.ErrPartial)
		w.mu.Lock()
		switch {
		case err != nil && !partial:
			if !a.failed {
				w.log.Warn("watchdog alert failed", append(w.attrs(s, a), "error", err.Error())...)
			}
			s.pending[0].failed = true
		case partial:
			w.log.Warn("watchdog alert partially delivered", append(w.attrs(s, a), "error", err.Error())...)
		case a.failed:
			w.log.Info("watchdog alert sent", w.attrs(s, a)...)
		}
		if err == nil || partial {
			s.pending = s.pending[1:]
			w.dirty = true
		}
		w.mu.Unlock()
		if err != nil && !partial {
			return // keep this and later alerts queued, in order
		}
	}
}

// attrs are the log fields of an alert. Device keys are never logged.
func (w *Watchdog) attrs(s *state, a alert) []any {
	return []any{"principal", s.Principal, "audiences", s.Audiences, "alert", a.word(),
		"last_seen", a.lastSeen()}
}
