package watchdog

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/push"
)

// A loss alert that fails must still be sent after the principal recovers,
// followed by the restored alert (spec §5: delayed, never lost).
func TestAlertsSurviveRecoveryDuringOutage(t *testing.T) {
	w, f := setup()
	f.err = errors.New("upstream: timeout")
	if w.Check(context.Background(), t0.Add(11*time.Minute)) == nil {
		t.Fatal("failed alert not reported")
	}
	w.Beat("host-a-monitor", t0.Add(12*time.Minute))
	w.Check(context.Background(), t0.Add(13*time.Minute))
	f.err = nil
	check(t, w, 14*time.Minute)
	check(t, w, 15*time.Minute)
	var got []string
	for _, s := range f.sent {
		got = append(got, s.msg.Body)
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
	w, f := setup()
	f.err = fmt.Errorf("upstream: %w", push.ErrPartial)
	if err := w.Check(context.Background(), t0.Add(11*time.Minute)); !errors.Is(err, push.ErrPartial) {
		t.Fatalf("partial delivery not reported: %v", err)
	}
	f.err = nil
	check(t, w, 12*time.Minute)
	check(t, w, 13*time.Minute)
	if len(f.sent) != 0 {
		t.Errorf("alert sent again: %v", f.sent)
	}
}
