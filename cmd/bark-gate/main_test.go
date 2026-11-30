package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/barktest"
	"github.com/d0u9/bark-gate/internal/config"
)

const (
	hdrToken = "EXAMPLETOKENHEADER0000000000000000"
	urlToken = "EXAMPLETOKENURL00000000000000000000"
	prefix   = "EXAMPLEPREFIX"
	password = "EXAMPLEPASSWORD0000"
)

var secrets = []string{"EXAMPLETOKEN", "EXAMPLEDEVICEKEY", prefix, password, barktest.Marker, "SECRET"}

func configText(barkURL, listen string) string {
	return `
listen: ` + listen + `
upstream:
  url: ` + barkURL + `
  prefix: EXAMPLEPREFIX
  timeout: 2s
  user: EXAMPLEUSER
  password: EXAMPLEPASSWORD0000
audiences:
  alice: [EXAMPLEDEVICEKEY1, EXAMPLEDEVICEKEY2]
  home: [EXAMPLEDEVICEKEY2, EXAMPLEDEVICEKEY3]
principals:
  host-a-monitor:
    token: EXAMPLETOKENHEADER0000000000000000
    via: header
    audiences: [alice]
    set: {group: monitor}
    heartbeat:
      timeout: 10m
      notify: [alice, home]
      set: {level: timeSensitive}
  bob-shortcut:
    token: EXAMPLETOKENURL00000000000000000000
    via: url
    audiences: [home]
`
}

// TestEndToEnd runs the real wiring against a fake bark-server: a push, a
// heartbeat, a lost alert and a restored alert.
func TestEndToEnd(t *testing.T) {
	bark := barktest.NewServer(t, prefix, "EXAMPLEUSER", password)
	cfg, err := config.Load(strings.NewReader(configText(bark.URL, "127.0.0.1:0")))
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var clock atomic.Int64
	clock.Store(t0.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	logger, log := barktest.NewLog(t, secrets...)
	handler, wd := build(cfg, logger, now)
	gate := httptest.NewServer(handler)
	defer gate.Close()

	do := func(method, target, auth, body string) int {
		t.Helper()
		r, _ := http.NewRequest(method, gate.URL+target, strings.NewReader(body))
		if auth != "" {
			r.Header.Set("Authorization", auth)
			r.Header.Set("Content-Type", "application/json")
		}
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}

	if code := do("POST", "/push/alice", "Bearer "+hdrToken, `{"title":"t","body":"b","level":"critical"}`); code != 200 {
		t.Fatalf("header push: %d", code)
	}
	if code := do("GET", "/push/home?k="+urlToken+"&body=%E4%B8%AD", "", ""); code != 200 {
		t.Fatalf("url push: %d", code)
	}
	if code := do("POST", "/push/alice?k="+urlToken, "", ""); code != 404 {
		t.Fatalf("denied push: %d", code)
	}
	if code := do("POST", "/heartbeat", "Bearer "+hdrToken, ""); code != 204 {
		t.Fatalf("heartbeat: %d", code)
	}
	beat := now()

	clock.Store(t0.Add(5 * time.Minute).UnixNano())
	if err := wd.Check(context.Background(), now()); err != nil {
		t.Fatal(err)
	}
	clock.Store(t0.Add(11 * time.Minute).UnixNano())
	if err := wd.Check(context.Background(), now()); err != nil {
		t.Fatal(err)
	}
	clock.Store(t0.Add(20 * time.Minute).UnixNano())
	if code := do("POST", "/heartbeat", "Bearer "+hdrToken, ""); code != 204 {
		t.Fatalf("heartbeat: %d", code)
	}
	if err := wd.Check(context.Background(), now()); err != nil {
		t.Fatal(err)
	}

	alertKeys := []any{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2", "EXAMPLEDEVICEKEY3"}
	want := []map[string]any{
		{"device_keys": []any{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"}, "title": "t", "body": "b", "group": "monitor"},
		{"device_keys": []any{"EXAMPLEDEVICEKEY2", "EXAMPLEDEVICEKEY3"}, "body": "中"},
		{"device_keys": alertKeys, "level": "timeSensitive",
			"body": "host-a-monitor: heartbeat lost, last seen " + beat.Format(time.RFC3339)},
		{"device_keys": alertKeys, "level": "timeSensitive",
			"body": "host-a-monitor: heartbeat restored, last seen 2026-01-02T03:24:05Z"},
	}
	if got := bark.Requests(); !reflect.DeepEqual(got, want) {
		t.Errorf("bark-server received:\n%v\nwant:\n%v", got, want)
	}
	if n := len(log.Lines(t)); n != 5 {
		t.Errorf("%d log lines, want 5", n)
	}
}

// TestRun checks flags, startup and graceful shutdown of the real process
// entry point.
func TestRun(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-version"}, &out, &errOut); code != 0 || out.String() != "dev\n" {
		t.Errorf("-version: %d %q", code, out.String())
	}
	if code := run(context.Background(), nil, &out, &errOut); code != 2 {
		t.Errorf("no -config: %d", code)
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(configText("http://127.0.0.1:9", "127.0.0.1:0")), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run(context.Background(), []string{"-check", "-config", path}, &out, &errOut); code != 0 || out.String() != "configuration ok\n" {
		t.Errorf("-check: %d %q %q", code, out.String(), errOut.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	errOut.Reset()
	if code := run(ctx, []string{"-config", path}, &out, &errOut); code != 0 {
		t.Errorf("serve: exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), `"msg":"listening"`) || !strings.Contains(errOut.String(), `"msg":"stopped"`) {
		t.Errorf("startup and shutdown not logged: %s", errOut.String())
	}
	for _, s := range secrets {
		if strings.Contains(out.String()+errOut.String(), s) {
			t.Errorf("output contains %s", s)
		}
	}
}
