package watchdog

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/barktest"
	"github.com/d0u9/bark-gate/internal/push"
)

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

var target = Target{Principal: "host-a-monitor", Timeout: 10 * time.Minute, Audiences: []string{"alice"},
	Deliveries: []push.Delivery{{Keys: []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"}}}, Set: push.Set{"group": "monitor"}}

func setup() (*Watchdog, *barktest.Sender) {
	f := &barktest.Sender{}
	w, _ := New([]Target{target}, f, t0, Options{})
	return w, f
}

// setupLog is setup with a capturing logger.
func setupLog(t *testing.T) (*Watchdog, *barktest.Sender, *barktest.Log) {
	f := &barktest.Sender{}
	logger, log := barktest.NewLog(t, "EXAMPLEDEVICEKEY")
	w, _ := New([]Target{target}, f, t0, Options{Logger: logger})
	return w, f, log
}

func check(t *testing.T, w *Watchdog, at time.Duration) {
	t.Helper()
	w.Check(context.Background(), t0.Add(at))
}

// logged reports whether a log line has message msg.
func logged(t *testing.T, log *barktest.Log, msg string) bool {
	t.Helper()
	return slices.ContainsFunc(log.Lines(t), func(l map[string]any) bool { return l["msg"] == msg })
}

func TestGracePeriod(t *testing.T) {
	w, f := setup()
	check(t, w, 10*time.Minute)
	if len(f.All()) != 0 {
		t.Errorf("alert within grace period: %v", f.All())
	}
	check(t, w, 10*time.Minute+time.Second)
	if len(f.All()) != 1 || f.All()[0].Msg.Body != "host-a-monitor: heartbeat lost, last seen 2026-01-02T03:04:05Z" {
		t.Errorf("after grace period: %v", f.All())
	}
}

func TestLostOnceThenRestoredOnce(t *testing.T) {
	w, f := setup()
	w.Beat("host-a-monitor", t0.Add(time.Minute))
	for _, at := range []time.Duration{5, 12, 20, 60} {
		check(t, w, at*time.Minute)
	}
	want := []barktest.Sent{{Keys: []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"},
		Msg: push.Message{Body: "host-a-monitor: heartbeat lost, last seen 2026-01-02T03:05:05Z", Set: push.Set{"group": "monitor"}}}}
	if !reflect.DeepEqual(f.All(), want) {
		t.Fatalf("lost: got %v", f.All())
	}

	w.Beat("host-a-monitor", t0.Add(61*time.Minute))
	w.Beat("host-a-monitor", t0.Add(30*time.Minute)) // out of order: ignored
	w.Beat("nobody", t0.Add(61*time.Minute))         // unknown: ignored
	for _, at := range []time.Duration{62, 63} {
		check(t, w, at*time.Minute)
	}
	if len(f.All()) != 2 || f.All()[1].Msg.Body != "host-a-monitor: heartbeat restored, last seen 2026-01-02T04:05:05Z" {
		t.Errorf("restored: got %v", f.All())
	}
}

func TestCustomAlertTitles(t *testing.T) {
	const lostDefault = "host-a-monitor: heartbeat lost, last seen 2026-01-02T03:04:05Z"
	const restoredDefault = "host-a-monitor: heartbeat restored, last seen 2026-01-02T03:16:05Z"
	const lostCustom = "Timeout: 10m0s\nLast heartbeat: 2026-01-02T03:04:05Z"
	const restoredCustom = "Timeout: 10m0s\nLast heartbeat: 2026-01-02T03:16:05Z"
	for _, tc := range []struct {
		name, lost, restored, lostBody, restoredBody string
	}{
		{"neither", "", "", lostDefault, restoredDefault},
		{"lost only", "Offline", "", lostCustom, restoredDefault},
		{"restored only", "", "Online", lostDefault, restoredCustom},
		{"both", "Offline", "Online", lostCustom, restoredCustom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := target
			target.LostTitle, target.RestoredTitle = tc.lost, tc.restored
			f := &barktest.Sender{}
			w, err := New([]Target{target}, f, t0, Options{})
			if err != nil {
				t.Fatal(err)
			}
			check(t, w, 11*time.Minute)
			w.Beat(target.Principal, t0.Add(12*time.Minute))
			check(t, w, 13*time.Minute)
			want := []barktest.Sent{
				{Keys: target.Deliveries[0].Keys, Msg: push.Message{Title: tc.lost, Body: tc.lostBody, Set: target.Set}},
				{Keys: target.Deliveries[0].Keys, Msg: push.Message{Title: tc.restored, Body: tc.restoredBody, Set: target.Set}},
			}
			if !reflect.DeepEqual(f.All(), want) {
				t.Errorf("alerts: got %v, want %v", f.All(), want)
			}
		})
	}
}

func TestCustomAlertTitlesWithAudiencePrefixes(t *testing.T) {
	target := target
	target.LostTitle, target.RestoredTitle = "Offline", "Online"
	target.Deliveries = []push.Delivery{
		{Keys: []string{"EXAMPLEDEVICEKEY1"}, Prefix: "Monitor"},
		{Keys: []string{"EXAMPLEDEVICEKEY2"}},
	}
	f := &barktest.Sender{}
	w, err := New([]Target{target}, f, t0, Options{})
	if err != nil {
		t.Fatal(err)
	}
	check(t, w, 11*time.Minute)
	w.Beat(target.Principal, t0.Add(12*time.Minute))
	check(t, w, 13*time.Minute)
	var titles []string
	for _, sent := range f.All() {
		titles = append(titles, sent.Msg.Title)
	}
	if want := []string{"Monitor Offline", "Offline", "Monitor Online", "Online"}; !reflect.DeepEqual(titles, want) {
		t.Errorf("alert titles: got %q, want %q", titles, want)
	}
}

func TestFailedAlertIsRetried(t *testing.T) {
	w, f, log := setupLog(t)
	f.SetErr(errors.New("upstream: timeout"))
	if check(t, w, 11*time.Minute); !logged(t, log, "watchdog alert failed") {
		t.Fatal("failed alert not logged")
	}
	f.SetErr(nil)
	check(t, w, 12*time.Minute)
	check(t, w, 13*time.Minute)
	if len(f.All()) != 1 || f.All()[0].Msg.Body != "host-a-monitor: heartbeat lost, last seen 2026-01-02T03:04:05Z" {
		t.Errorf("retry: got %v", f.All())
	}
}

func TestInterval(t *testing.T) {
	for want, timeouts := range map[time.Duration][]time.Duration{
		time.Minute:      {45 * time.Minute, 4 * time.Minute},
		30 * time.Second: {45 * time.Minute, 2 * time.Minute},
	} {
		var targets []Target
		for _, d := range timeouts {
			targets = append(targets, Target{Timeout: d})
		}
		if got := Interval(targets); got != want {
			t.Errorf("%v: got %v, want %v", timeouts, got, want)
		}
	}
	if Interval(nil) != time.Minute {
		t.Error("no targets")
	}
}

func TestConcurrentBeatAndCheck(t *testing.T) {
	w, _ := setup()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 1000 {
			w.Beat("host-a-monitor", t0.Add(time.Duration(i)*time.Second))
		}
	}()
	for i := range 100 {
		w.Check(context.Background(), t0.Add(time.Duration(i)*time.Minute))
	}
	<-done
}

// A loss alert that fails must still be sent after the principal recovers,
// followed by the restored alert (spec §5: delayed, never lost).
func TestAlertsSurviveRecoveryDuringOutage(t *testing.T) {
	w, f, log := setupLog(t)
	f.SetErr(errors.New("upstream: timeout"))
	if check(t, w, 11*time.Minute); !logged(t, log, "watchdog alert failed") {
		t.Fatal("failed alert not logged")
	}
	w.Beat("host-a-monitor", t0.Add(12*time.Minute))
	w.Check(context.Background(), t0.Add(13*time.Minute))
	f.SetErr(nil)
	check(t, w, 14*time.Minute)
	check(t, w, 15*time.Minute)
	var got []string
	for _, s := range f.All() {
		got = append(got, s.Msg.Body)
	}
	want := []string{
		"host-a-monitor: heartbeat lost, last seen 2026-01-02T03:04:05Z",
		"host-a-monitor: heartbeat restored, last seen 2026-01-02T03:16:05Z",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// An alert that reached some device keys is not sent again.
func TestPartialDeliveryIsNotRepeated(t *testing.T) {
	w, f, log := setupLog(t)
	f.SetErr(fmt.Errorf("upstream: %w", push.ErrPartial))
	if check(t, w, 11*time.Minute); !logged(t, log, "watchdog alert partially delivered") {
		t.Fatal("partial delivery not logged")
	}
	f.SetErr(nil)
	check(t, w, 12*time.Minute)
	check(t, w, 13*time.Minute)
	if len(f.All()) != 0 {
		t.Errorf("alert sent again: %v", f.All())
	}
}
