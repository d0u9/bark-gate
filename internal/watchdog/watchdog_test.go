package watchdog

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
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
	if want := []string{"Monitor Offline", "Offline", "Monitor Online", "Online"}; !slices.Equal(titles(f), want) {
		t.Errorf("alert titles: got %q, want %q", titles(f), want)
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

// twoPrefixes is target with one delivery per title prefix: "A" and "B".
func twoPrefixes() Target {
	target := target
	target.Deliveries = []push.Delivery{
		{Keys: []string{"EXAMPLEDEVICEKEY1"}, Prefix: "A"},
		{Keys: []string{"EXAMPLEDEVICEKEY2"}, Prefix: "B"},
	}
	return target
}

// titles returns the title of every send; without custom titles it is the
// prefix of the delivery.
func titles(f *barktest.Sender) []string {
	var out []string
	for _, s := range f.All() {
		out = append(out, s.Msg.Title)
	}
	return out
}

// A delivery that failed is retried alone, also after a restart, and does not
// hold back later alerts to the other recipients (spec §5).
func TestOnlyFailedDeliveryIsRetried(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watchdog.json")
	w, f, log := start(t, file, 0, twoPrefixes())
	f.SetKeyErr("EXAMPLEDEVICEKEY2", errors.New("upstream: timeout"))
	check(t, w, 11*time.Minute)
	w.Beat("host-a-monitor", t0.Add(12*time.Minute))
	check(t, w, 13*time.Minute)
	if got := titles(f); !slices.Equal(got, []string{"A", "A"}) {
		t.Fatalf("during the failure: sent to %q", got)
	}
	if logged(t, log, "watchdog alert partially delivered") {
		t.Error("timeout logged as a partial delivery")
	}

	w, f, _ = start(t, file, 14*time.Minute, twoPrefixes())
	check(t, w, 15*time.Minute)
	check(t, w, 16*time.Minute)
	want := []string{
		"host-a-monitor: heartbeat lost, last seen 2026-01-02T03:04:05Z",
		"host-a-monitor: heartbeat restored, last seen 2026-01-02T03:16:05Z",
	}
	if !slices.Equal(titles(f), []string{"B", "B"}) || !slices.Equal(bodies(f), want) {
		t.Errorf("after restart: sent %q to %q", bodies(f), titles(f))
	}
	if s := saved(t, file); len(s) != 0 {
		t.Errorf("state after delivery: %v", s)
	}
}

// Recipients who reject an alert that others got are not alerted again.
func TestRejectedDeliveryIsNotRepeated(t *testing.T) {
	w, f, log := start(t, "", 0, twoPrefixes())
	f.SetKeyErr("EXAMPLEDEVICEKEY2", fmt.Errorf("upstream: %w", push.ErrRejected))
	check(t, w, 11*time.Minute)
	f.SetKeyErr("EXAMPLEDEVICEKEY2", nil)
	check(t, w, 12*time.Minute)
	if got := titles(f); !slices.Equal(got, []string{"A"}) {
		t.Errorf("sent to %q", got)
	}
	if !logged(t, log, "watchdog alert partially delivered") {
		t.Error("partial delivery not logged")
	}
}

// An alert everyone rejected reached nobody, so it is retried.
func TestAlertRejectedByAllIsRetried(t *testing.T) {
	w, f, _ := start(t, "", 0, twoPrefixes())
	f.SetErr(push.ErrRejected)
	check(t, w, 11*time.Minute)
	f.SetErr(nil)
	check(t, w, 12*time.Minute)
	if got := titles(f); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("sent to %q", got)
	}
}

// Progress made on an alert already in the state file is saved too, so a
// restart does not repeat a delivery.
func TestDeliveryProgressSurvivesRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watchdog.json")
	w, f, _ := start(t, file, 0, twoPrefixes())
	f.SetErr(errors.New("upstream: timeout"))
	check(t, w, 11*time.Minute)
	f.SetErr(nil)
	f.SetKeyErr("EXAMPLEDEVICEKEY2", errors.New("upstream: timeout"))
	check(t, w, 12*time.Minute)

	w, f, _ = start(t, file, 13*time.Minute, twoPrefixes())
	check(t, w, 14*time.Minute)
	if got := titles(f); !slices.Equal(got, []string{"B"}) {
		t.Errorf("after restart: sent to %q", got)
	}
}

// queueTwo returns a watchdog whose lost and restored alerts are both queued.
func queueTwo(t *testing.T) (*Watchdog, *barktest.Sender) {
	t.Helper()
	w, f, _ := start(t, "", 0, twoPrefixes())
	f.SetErr(errors.New("upstream: timeout"))
	check(t, w, 11*time.Minute)
	w.Beat("host-a-monitor", t0.Add(12*time.Minute))
	check(t, w, 13*time.Minute)
	f.SetErr(nil)
	return w, f
}

// bodiesTo returns the bodies sent under title.
func bodiesTo(f *barktest.Sender, title string) []string {
	var out []string
	for _, s := range f.All() {
		if s.Msg.Title == title {
			out = append(out, s.Msg.Body)
		}
	}
	return out
}

// A later alert never overtakes one the same recipients still wait for, even
// if bark-server recovers within one check.
func TestAlertsStayInOrderPerPrefix(t *testing.T) {
	w, f := queueTwo(t)
	f.SetKeyErr("EXAMPLEDEVICEKEY2", errors.New("upstream: timeout"), nil)
	check(t, w, 14*time.Minute)
	if got := bodiesTo(f, "B"); len(got) != 0 {
		t.Fatalf("overtook the failed alert: %q", got)
	}
	check(t, w, 15*time.Minute)
	if a, b := bodiesTo(f, "A"), bodiesTo(f, "B"); len(a) != 2 || !slices.Equal(a, b) {
		t.Errorf("A got %q, B got %q", a, b)
	}
}

// A rejection that settles an alert does not hold back the next one.
func TestSettledRejectionDoesNotBlock(t *testing.T) {
	w, f := queueTwo(t)
	f.SetKeyErr("EXAMPLEDEVICEKEY2", push.ErrRejected, nil)
	check(t, w, 14*time.Minute)
	if got := bodiesTo(f, "B"); !slices.Equal(got, bodiesTo(f, "A")[1:]) {
		t.Errorf("B got %q", got)
	}
}
