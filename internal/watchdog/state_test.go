package watchdog

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/barktest"
	"github.com/d0u9/bark-gate/internal/push"
)

// start creates a watchdog on file at t0+at with the given targets, logging
// through a capturing logger.
func start(t *testing.T, file string, at time.Duration, targets ...Target) (*Watchdog, *barktest.Sender, *barktest.Log) {
	t.Helper()
	logger, log := barktest.NewLog(t, "EXAMPLEDEVICEKEY")
	f := &barktest.Sender{}
	w, err := New(targets, f, t0.Add(at), Options{Logger: logger, StateFile: file})
	if err != nil {
		t.Fatal(err)
	}
	return w, f, log
}

func bodies(f *barktest.Sender) []string {
	var out []string
	for _, s := range f.All() {
		out = append(out, s.Msg.Body)
	}
	return out
}

func msgs(t *testing.T, log *barktest.Log) []any {
	var out []any
	for _, l := range log.Lines(t) {
		out = append(out, l["msg"])
	}
	return out
}

// saved reads the state file; it fails the test if the file is not valid.
func saved(t *testing.T, file string) map[string]record {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]record
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatalf("state file: %v", err)
	}
	return s
}

func TestLostSurvivesRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watchdog.json")
	w, f, _ := start(t, file, 0, target)
	check(t, w, 11*time.Minute)
	if len(f.All()) != 1 {
		t.Fatalf("lost not sent: %v", bodies(f))
	}

	w, f, log := start(t, file, 30*time.Minute, target)
	check(t, w, 31*time.Minute)
	if len(f.All()) != 0 {
		t.Fatalf("alert without a heartbeat: %v", bodies(f))
	}
	w.Beat("host-a-monitor", t0.Add(32*time.Minute))
	check(t, w, 33*time.Minute)
	check(t, w, 34*time.Minute)
	want := []string{"host-a-monitor: heartbeat restored, last seen 2026-01-02T03:36:05Z"}
	if !reflect.DeepEqual(bodies(f), want) {
		t.Errorf("got %q, want %q", bodies(f), want)
	}
	if got := msgs(t, log); !reflect.DeepEqual(got, []any{"heartbeat restored"}) {
		t.Errorf("log: %v", got)
	}
	if s := saved(t, file); len(s) != 0 {
		t.Errorf("state after recovery: %v", s)
	}
}

// A timeout made longer while lost does not count as a heartbeat.
func TestLongerTimeoutKeepsLost(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watchdog.json")
	w, _, _ := start(t, file, 0, target)
	check(t, w, 11*time.Minute)
	longer := target
	longer.Timeout = time.Hour
	w, f, _ := start(t, file, 12*time.Minute, longer)
	check(t, w, 13*time.Minute)
	if len(f.All()) != 0 {
		t.Errorf("restored without a heartbeat: %v", bodies(f))
	}
}

func TestHealthyRestartStartsGracePeriod(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watchdog.json")
	w, _, _ := start(t, file, 0, target)
	check(t, w, 5*time.Minute)
	w, f, _ := start(t, file, 8*time.Minute, target)
	check(t, w, 18*time.Minute)
	if len(f.All()) != 0 {
		t.Errorf("alert within grace period: %v", bodies(f))
	}
	check(t, w, 18*time.Minute+time.Second)
	if want := []string{"host-a-monitor: heartbeat lost, last seen 2026-01-02T03:12:05Z"}; !reflect.DeepEqual(bodies(f), want) {
		t.Errorf("got %q, want %q", bodies(f), want)
	}
}

func TestCorruptStateIsIgnored(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watchdog.json")
	if err := os.WriteFile(file, []byte("\x00not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	w, f, log := start(t, file, 0, target)
	if got := msgs(t, log); !reflect.DeepEqual(got, []any{"watchdog state unreadable, starting without it"}) {
		t.Errorf("log: %v", got)
	}
	check(t, w, 10*time.Minute)
	if len(f.All()) != 0 {
		t.Errorf("alert within grace period: %v", bodies(f))
	}
	if s := saved(t, file); len(s) != 0 {
		t.Errorf("corrupt file not replaced: %v", s)
	}
}

func TestRemovedPrincipalIsDropped(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watchdog.json")
	w, _, _ := start(t, file, 0, target)
	check(t, w, 11*time.Minute)
	other := Target{Principal: "host-b-monitor", Timeout: 10 * time.Minute, Deliveries: []push.Delivery{{Keys: []string{"EXAMPLEDEVICEKEY3"}}}}
	w, f, _ := start(t, file, 12*time.Minute, other)
	w.Beat("host-a-monitor", t0.Add(13*time.Minute))
	check(t, w, 14*time.Minute)
	if len(f.All()) != 0 {
		t.Errorf("alert for a removed principal: %v", bodies(f))
	}
	if s := saved(t, file); len(s) != 0 {
		t.Errorf("removed principal still saved: %v", s)
	}
}

// An alert queued during an outage is sent after a restart (spec §5:
// delayed, never lost), and its failure and late success are logged once.
func TestQueuedAlertSurvivesRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watchdog.json")
	w, f, log := start(t, file, 0, target)
	f.SetErr(errors.New("upstream: timeout"))
	w.Check(context.Background(), t0.Add(11*time.Minute))
	w.Check(context.Background(), t0.Add(12*time.Minute))
	if got := msgs(t, log); !reflect.DeepEqual(got, []any{"heartbeat lost", "watchdog alert failed"}) {
		t.Errorf("log before restart: %v", got)
	}

	w, f, log = start(t, file, 13*time.Minute, target)
	check(t, w, 14*time.Minute)
	if want := []string{"host-a-monitor: heartbeat lost, last seen 2026-01-02T03:04:05Z"}; !reflect.DeepEqual(bodies(f), want) {
		t.Errorf("got %q, want %q", bodies(f), want)
	}
	if got := msgs(t, log); !reflect.DeepEqual(got, []any{"watchdog alert sent"}) {
		t.Errorf("log after restart: %v", got)
	}
}

func TestPartialDeliveryIsLogged(t *testing.T) {
	w, f, log := start(t, "", 0, target)
	f.SetErr(push.ErrPartial)
	w.Check(context.Background(), t0.Add(11*time.Minute))
	want := []any{"heartbeat lost", "watchdog alert partially delivered"}
	if got := msgs(t, log); !reflect.DeepEqual(got, want) {
		t.Errorf("log: %v, want %v", got, want)
	}
	l := log.Lines(t)[0]
	if l["level"] != "INFO" || l["principal"] != "host-a-monitor" || !reflect.DeepEqual(l["audiences"], []any{"alice"}) ||
		l["last_seen"] != "2026-01-02T03:04:05Z" {
		t.Errorf("lost line: %v", l)
	}
}

func TestStateDirectoryMustExist(t *testing.T) {
	file := filepath.Join(t.TempDir(), "missing", "watchdog.json")
	if _, err := New([]Target{target}, &barktest.Sender{}, t0, Options{StateFile: file}); err == nil {
		t.Error("missing directory accepted")
	}
}

// CheckStateFile is what -check and startup run (spec §5, §7).
func TestCheckStateFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks do not apply to root")
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "watchdog.json")
	logger, log := barktest.NewLog(t)
	if err := CheckStateFile("", logger); err != nil {
		t.Errorf("no state file: %v", err)
	}
	missing := filepath.Join(dir, "missing", "watchdog.json")
	if err := CheckStateFile(missing, logger); err == nil || !strings.Contains(err.Error(), filepath.Dir(missing)) {
		t.Errorf("missing directory: %v", err)
	}
	if err := CheckStateFile(file, logger); err != nil {
		t.Errorf("writable directory, no file: %v", err)
	}
	if err := os.WriteFile(file, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CheckStateFile(file, logger); err != nil || len(log.Lines(t)) != 1 {
		t.Errorf("corrupt file: %v, log %q", err, log.String())
	}
	if err := os.Chmod(file, 0o200); err != nil {
		t.Fatal(err)
	}
	if err := CheckStateFile(file, logger); err == nil || !strings.Contains(err.Error(), file) {
		t.Errorf("unreadable file: %v", err)
	}
	os.Remove(file)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if err := CheckStateFile(file, logger); err == nil || !strings.Contains(err.Error(), "not writable") {
		t.Errorf("read-only directory: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("files left behind: %v", entries)
	}
}

// A host without a battery-backed clock can restart with a time before the
// saved last heartbeat. Only a heartbeat restores the principal (spec §5).
func TestClockBehindSavedState(t *testing.T) {
	file := filepath.Join(t.TempDir(), "watchdog.json")
	w, _, _ := start(t, file, 0, target)
	check(t, w, 11*time.Minute)

	w, f, _ := start(t, file, -3*time.Hour, target)
	check(t, w, -3*time.Hour+time.Minute)
	check(t, w, 12*time.Minute) // the clock is corrected
	if len(f.All()) != 0 {
		t.Fatalf("alert without a heartbeat: %q", bodies(f))
	}

	w, f, _ = start(t, file, -3*time.Hour, target)
	w.Beat("host-a-monitor", t0.Add(-3*time.Hour+time.Minute))
	check(t, w, -3*time.Hour+2*time.Minute)
	if want := []string{"host-a-monitor: heartbeat restored, last seen 2026-01-02T00:05:05Z"}; !reflect.DeepEqual(bodies(f), want) {
		t.Errorf("got %q, want %q", bodies(f), want)
	}
}
