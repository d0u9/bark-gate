package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

var secrets = []string{"EXAMPLETOKEN", "EXAMPLEDEVICEKEY", prefix, password, barktest.Marker, "SECRET",
	"EXAMPLEAPPKEY", "EXAMPLEDEVICETOKEN"}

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
	handler, wd, err := build(cfg, logger, now)
	if err != nil {
		t.Fatal(err)
	}
	gate := httptest.NewServer(handler)
	defer gate.Close()

	do := func(method, target, auth, body string) int {
		code, _ := call(t, method, gate.URL+target, auth, body)
		return code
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
	wd.Check(context.Background(), now())
	clock.Store(t0.Add(11 * time.Minute).UnixNano())
	wd.Check(context.Background(), now())
	clock.Store(t0.Add(20 * time.Minute).UnixNano())
	if code := do("POST", "/heartbeat", "Bearer "+hdrToken, ""); code != 204 {
		t.Fatalf("heartbeat: %d", code)
	}
	wd.Check(context.Background(), now())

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
	// Five requests and the two watchdog changes.
	var changes []any
	for _, l := range log.Lines(t) {
		if l["msg"] != "request" {
			changes = append(changes, []any{l["msg"], l["principal"], l["audiences"], l["last_seen"]})
		}
	}
	wantChanges := []any{
		[]any{"heartbeat lost", "host-a-monitor", []any{"alice", "home"}, beat.Format(time.RFC3339)},
		[]any{"heartbeat restored", "host-a-monitor", []any{"alice", "home"}, "2026-01-02T03:24:05Z"},
	}
	if n := len(log.Lines(t)); n != 7 || !reflect.DeepEqual(changes, wantChanges) {
		t.Errorf("%d log lines, watchdog lines %v, want 7 and %v", n, changes, wantChanges)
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

	// The documentation's placeholder secrets are public: refused, naming the
	// items but not the values.
	dir := t.TempDir()
	example := filepath.Join(dir, "example.yaml")
	if err := os.WriteFile(example, []byte(configText("http://127.0.0.1:9", "127.0.0.1:0")), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"-check", "-config", example}, &out, &errOut); code != 1 ||
		!strings.Contains(errOut.String(), "principals.host-a-monitor.token: still the example value") ||
		strings.Contains(errOut.String(), "EXAMPLETOKEN") || out.Len() != 0 {
		t.Errorf("-check of placeholders: %d %q %q", code, out.String(), errOut.String())
	}
	errOut.Reset()
	// Bounded, so a missing refusal fails here instead of serving forever.
	refuse, cancelRefuse := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelRefuse()
	if code := run(refuse, []string{"-config", example}, &out, &errOut); code != 1 {
		t.Errorf("serving placeholders: exit %d", code)
	}

	// From here on, obviously fake values without the placeholder marker.
	fake := strings.ReplaceAll(configText("http://127.0.0.1:9", "127.0.0.1:0"), "EXAMPLE", "FAKE")
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte(fake), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"-check", "-config", path}, &out, &errOut); code != 0 || out.String() != "configuration ok\n" || errOut.Len() != 0 {
		t.Errorf("-check: %d %q %q", code, out.String(), errOut.String())
	}
	// A config others can read still loads, with a warning.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if code := run(context.Background(), []string{"-check", "-config", path}, &out, &errOut); code != 0 || !strings.Contains(errOut.String(), "group or others can access it") {
		t.Errorf("-check of a 0644 config: %d %q", code, errOut.String())
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	// -check fails on a state file whose directory is missing, naming it.
	missing := filepath.Join(dir, "missing", "watchdog.json")
	withState := filepath.Join(dir, "state.yaml")
	if err := os.WriteFile(withState, []byte(fake+"watchdog:\n  state_file: "+missing+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := run(context.Background(), []string{"-check", "-config", withState}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), filepath.Dir(missing)) {
		t.Errorf("-check of a missing state directory: %d %q", code, errOut.String())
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

	// log.level applies to the running server.
	quiet := filepath.Join(dir, "quiet.yaml")
	if err := os.WriteFile(quiet, []byte(fake+"log:\n  level: warn\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	var quietErr bytes.Buffer
	if code := run(ctx, []string{"-config", quiet}, &out, &quietErr); code != 0 || quietErr.Len() != 0 {
		t.Errorf("serve at level warn: exit %d, output %q", code, quietErr.String())
	}
	for _, s := range append(secrets, "FAKETOKEN", "FAKEDEVICEKEY", "FAKEPREFIX", "FAKEPASSWORD") {
		if strings.Contains(out.String()+errOut.String(), s) {
			t.Errorf("output contains %s", s)
		}
	}
}

// TestEndToEndApp registers a device through the App channel of a
// bark-server without url_prefix, then pushes to it.
func TestEndToEndApp(t *testing.T) {
	const appKey = "EXAMPLEAPPKEY0000000000000000000"
	bark := barktest.NewServer(t, "", "EXAMPLEUSER", password)
	text := strings.Replace(configText(bark.URL, "127.0.0.1:0"), "  prefix: EXAMPLEPREFIX\n", "", 1)
	text += "app:\n  key: " + appKey + "\n"
	cfg, err := config.Load(strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	logger, log := barktest.NewLog(t, secrets...)
	handler, _, err := build(cfg, logger, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	gate := httptest.NewServer(handler)
	defer gate.Close()

	get := func(target string) (int, string) { return call(t, "GET", gate.URL+target, "", "") }
	if code, body := get("/app/" + appKey + "/ping"); code != 200 || !strings.Contains(body, "pong") {
		t.Errorf("ping: %d %s", code, body)
	}
	code, body := get("/app/" + appKey + "/register?devicetoken=EXAMPLEDEVICETOKEN1&device_type=ios&key=EXAMPLEDEVICEKEY1")
	if code != 200 || !strings.Contains(body, `"key":"EXAMPLEDEVICEKEY1"`) {
		t.Errorf("register: %d %s", code, body)
	}
	if code, _ := get("/app/" + appKey + "/push"); code != 404 {
		t.Errorf("push through the App channel: %d", code)
	}
	if code, _ := get("/app/EXAMPLEAPPKEYWRONG00000000000000/ping"); code != 404 {
		t.Errorf("wrong key: %d", code)
	}

	if code, _ := call(t, "POST", gate.URL+"/push/alice", "Bearer "+hdrToken, `{"body":"b"}`); code != 200 {
		t.Fatalf("push: %d", code)
	}

	want := url.Values{"devicetoken": {"EXAMPLEDEVICETOKEN1"}, "device_type": {"ios"}, "key": {"EXAMPLEDEVICEKEY1"}}
	if got := bark.Registrations(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("registrations %v", got)
	}
	if len(bark.Requests()) != 1 {
		t.Errorf("pushes %v", bark.Requests())
	}
	if n := len(log.Lines(t)); n != 5 {
		t.Errorf("%d log lines, want 5", n)
	}
}

// call sends one request; auth, when set, also marks the body as JSON.
func call(t *testing.T, method, target, auth, body string) (int, string) {
	t.Helper()
	r, _ := http.NewRequest(method, target, strings.NewReader(body))
	if auth != "" {
		r.Header.Set("Authorization", auth)
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}
