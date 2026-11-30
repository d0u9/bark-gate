package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/access"
	"github.com/d0u9/bark-gate/internal/push"
	"github.com/d0u9/bark-gate/internal/ratelimit"
	"github.com/d0u9/bark-gate/internal/watchdog"
)

const (
	hdrToken = "EXAMPLETOKENHEADER0000000000000000"
	urlToken = "EXAMPLETOKENURL00000000000000000000"
)

// secrets must never appear in a log line or a response.
var secrets = []string{"EXAMPLETOKEN", "EXAMPLEDEVICEKEY", "EXAMPLEPREFIX", "SECRET"}

// newLog returns the logger every test uses. At cleanup it fails the test
// if any secret was logged.
func newLog(t *testing.T) (*slog.Logger, *bytes.Buffer) {
	buf := &bytes.Buffer{}
	t.Cleanup(func() {
		for _, s := range secrets {
			if strings.Contains(buf.String(), s) {
				t.Errorf("log contains %s:\n%s", s, buf)
			}
		}
	})
	return slog.New(slog.NewJSONHandler(buf, nil)), buf
}

func logLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatalf("log line is not JSON: %v", err)
		}
		out = append(out, m)
	}
	return out
}

// fakeSender records what it was asked to send.
type fakeSender struct {
	keys []string
	msg  push.Message
	err  error
}

func (f *fakeSender) Send(_ context.Context, keys []string, m push.Message) error {
	f.keys, f.msg = keys, m
	return f.err
}

type env struct {
	srv    *Server
	sender *fakeSender
	log    *bytes.Buffer
}

func newEnv(t *testing.T) env {
	t.Helper()
	dir, err := access.New(map[string][]string{
		"alice": {"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"},
		"bob":   {"EXAMPLEDEVICEKEY3"},
	}, []access.Principal{
		{Name: "host-a-monitor", Token: hdrToken, Via: access.ViaHeader, Audiences: []string{"alice"},
			Set: push.Set{"level": "timeSensitive", "group": "monitor"}},
		{Name: "bob-shortcut", Token: urlToken, Via: access.ViaURL, Audiences: []string{"bob"}, Heartbeat: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	logger, capture := newLog(t)
	sender := &fakeSender{}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	// bob-shortcut's grace period has already run out at now.
	wd := watchdog.New([]watchdog.Target{{Principal: "bob-shortcut", Timeout: 10 * time.Minute,
		Keys: []string{"EXAMPLEDEVICEKEY3"}}}, sender, now.Add(-20*time.Minute))
	srv := New(Options{Directory: dir, Limits: push.DefaultLimits, Sender: sender, Logger: logger, Watchdog: wd,
		Rates: map[string]ratelimit.Rate{"bob-shortcut": {N: 2, Per: time.Minute}},
		Now:   func() time.Time { return now }})
	return env{srv, sender, capture}
}

type req struct {
	method, target, auth, contentType, body string
}

func (e env) do(t *testing.T, q req) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(q.method, q.target, strings.NewReader(q.body))
	if q.auth != "" {
		r.Header.Set("Authorization", q.auth)
	}
	if q.contentType != "" {
		r.Header.Set("Content-Type", q.contentType)
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, r)
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("%s %s: missing Cache-Control: no-store", q.method, q.target)
	}
	for _, s := range secrets {
		if strings.Contains(w.Body.String(), s) {
			t.Errorf("%s %s: response contains %s", q.method, q.target, s)
		}
	}
	return w
}

const json_ = "application/json"

var bearer = "Bearer " + hdrToken

func TestDenialsAreIdentical(t *testing.T) {
	e := newEnv(t)
	ref := e.do(t, req{method: "GET", target: "/nothing-here"})
	if ref.Code != 404 || ref.Body.Len() != 0 {
		t.Fatalf("reference denial: %d %q", ref.Code, ref.Body)
	}
	cases := map[string]req{
		"no credential":           {method: "POST", target: "/push/alice", contentType: json_, body: `{"body":"b"}`},
		"no credential GET":       {method: "GET", target: "/push/alice"},
		"no credential DELETE":    {method: "DELETE", target: "/push/alice"},
		"both credentials":        {method: "POST", target: "/push/alice?k=" + urlToken, auth: bearer, contentType: json_, body: `{"body":"b"}`},
		"header token in k":       {method: "GET", target: "/push/alice?k=" + hdrToken + "&body=b"},
		"url token in header":     {method: "POST", target: "/push/bob", auth: "Bearer " + urlToken, contentType: json_, body: `{"body":"b"}`},
		"wrong token":             {method: "POST", target: "/push/alice", auth: "Bearer EXAMPLETOKENWRONG00000000000000000", contentType: json_, body: `{"body":"b"}`},
		"not bearer":              {method: "POST", target: "/push/alice", auth: "Basic " + hdrToken, contentType: json_, body: `{"body":"b"}`},
		"empty bearer":            {method: "POST", target: "/push/alice", auth: "Bearer ", contentType: json_, body: `{"body":"b"}`},
		"two k":                   {method: "GET", target: "/push/bob?k=" + urlToken + "&k=" + urlToken + "&body=b"},
		"bad query":               {method: "GET", target: "/push/bob?k=" + urlToken + "&body=%zz"},
		"audience not granted":    {method: "POST", target: "/push/bob", auth: bearer, contentType: json_, body: `{"body":"b"}`},
		"audience not existing":   {method: "POST", target: "/push/nobody", auth: bearer, contentType: json_, body: `{"body":"b"}`},
		"unauth unknown audience": {method: "POST", target: "/push/nobody", contentType: json_, body: `{"body":"b"}`},
		"empty audience":          {method: "POST", target: "/push/", auth: bearer, contentType: json_, body: `{"body":"b"}`},
		"nested path":             {method: "POST", target: "/push/alice/x", auth: bearer, contentType: json_, body: `{"body":"b"}`},
		"encoded slash":           {method: "POST", target: "/push/alice%2Fx", auth: bearer, contentType: json_, body: `{"body":"b"}`},
		"bark-server path":        {method: "POST", target: "/some-prefix/push", auth: bearer, contentType: json_, body: `{"body":"b"}`},
		"unclean path":            {method: "POST", target: "/push/../push/alice", contentType: json_, body: `{"body":"b"}`},
		"unauth over-long body":   {method: "POST", target: "/push/alice", contentType: json_, body: strings.Repeat("x", maxBody+1)},
		"unauth wrong type":       {method: "POST", target: "/push/alice", contentType: "text/plain", body: "x"},
	}
	for name, q := range cases {
		w := e.do(t, q)
		if w.Code != ref.Code || w.Body.String() != ref.Body.String() || !reflect.DeepEqual(w.Header(), ref.Header()) {
			t.Errorf("%s: got %d %v %q, want %d %v %q", name, w.Code, w.Header(), w.Body, ref.Code, ref.Header(), ref.Body)
		}
	}
	if e.sender.keys != nil {
		t.Error("a denied request reached the sender")
	}
}

func TestPushHeader(t *testing.T) {
	e := newEnv(t)
	w := e.do(t, req{method: "POST", target: "/push/alice", auth: bearer, contentType: "application/json; charset=utf-8",
		body: `{"title":"t","body":"b","level":"critical","group":"x","device_keys":["SECRETKEY"],"device_key":"SECRETKEY"}`})
	if w.Code != 200 || w.Body.String() != `{"ok":true}` || w.Header().Get("Content-Type") != json_ {
		t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body)
	}
	if want := []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"}; !reflect.DeepEqual(e.sender.keys, want) {
		t.Errorf("keys %v", e.sender.keys)
	}
	want := push.Message{Title: "t", Body: "b", Set: push.Set{"level": "timeSensitive", "group": "monitor"}}
	if !reflect.DeepEqual(e.sender.msg, want) {
		t.Errorf("message %+v", e.sender.msg)
	}
	l := logLines(t, e.log)[0]
	if l["principal"] != "host-a-monitor" || l["audience"] != "alice" || l["path"] != "/push/alice" ||
		l["method"] != "POST" || l["status"] != 200.0 || l["dropped"] != 4.0 || l["duration"] == nil {
		t.Errorf("log line %v", l)
	}
}

func TestPushURL(t *testing.T) {
	e := newEnv(t)
	q := url.Values{"k": {urlToken}, "title": {"中文 标题"}, "body": {"a+b"}, "device_keys": {"SECRETKEY"}}
	w := e.do(t, req{method: "GET", target: "/push/bob?" + q.Encode()})
	if w.Code != 200 {
		t.Fatalf("GET: %d", w.Code)
	}
	if want := (push.Message{Title: "中文 标题", Body: "a+b"}); !reflect.DeepEqual(e.sender.msg, want) {
		t.Errorf("GET message %+v", e.sender.msg)
	}
	if want := []string{"EXAMPLEDEVICEKEY3"}; !reflect.DeepEqual(e.sender.keys, want) {
		t.Errorf("keys %v", e.sender.keys)
	}
	// "+" in a query means a space (spec §14).
	e.do(t, req{method: "GET", target: "/push/bob?k=" + urlToken + "&body=a+b%2Bc"})
	if e.sender.msg.Body != "a b+c" {
		t.Errorf("plus decoding: %q", e.sender.msg.Body)
	}
	if l := logLines(t, e.log)[0]; l["path"] != "/push/bob" {
		t.Errorf("log path %v", l["path"])
	}
}

func TestPushURLPost(t *testing.T) {
	e := newEnv(t)
	w := e.do(t, req{method: "POST", target: "/push/bob?k=" + urlToken + "&title=SECRETquery", contentType: json_, body: `{"body":"b"}`})
	if w.Code != 200 || e.sender.msg.Body != "b" || e.sender.msg.Title != "" {
		t.Errorf("got %d %+v", w.Code, e.sender.msg)
	}
}

func TestErrorStatuses(t *testing.T) {
	cases := map[string]struct {
		q    req
		want int
	}{
		"header GET":         {req{method: "GET", target: "/push/alice?body=b", auth: bearer}, 405},
		"header PUT":         {req{method: "PUT", target: "/push/alice", auth: bearer, contentType: json_, body: `{"body":"b"}`}, 405},
		"url DELETE":         {req{method: "DELETE", target: "/push/bob?k=" + urlToken}, 405},
		"too large":          {req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `{"body":"` + strings.Repeat("x", maxBody) + `"}`}, 413},
		"wrong content type": {req{method: "POST", target: "/push/alice", auth: bearer, contentType: "text/plain", body: `{"body":"b"}`}, 415},
		"no content type":    {req{method: "POST", target: "/push/alice", auth: bearer, body: `{"body":"b"}`}, 415},
		"not JSON":           {req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `SECRET`}, 400},
		"JSON array":         {req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `["b"]`}, 400},
		"JSON null":          {req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `null`}, 400},
		"trailing data":      {req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `{"body":"b"}{}`}, 400},
		"non-string":         {req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `{"body":1}`}, 400},
		"no body field":      {req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `{"title":"SECRET"}`}, 400},
		"title too long":     {req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `{"body":"b","title":"` + strings.Repeat("x", 257) + `"}`}, 400},
		"url GET too long":   {req{method: "GET", target: "/push/bob?k=" + urlToken + "&body=" + strings.Repeat("x", 3073)}, 400},
	}
	for name, tc := range cases {
		e := newEnv(t)
		w := e.do(t, tc.q)
		if w.Code != tc.want || w.Body.Len() != 0 {
			t.Errorf("%s: got %d %q, want %d", name, w.Code, w.Body, tc.want)
		}
		if e.sender.keys != nil {
			t.Errorf("%s: reached the sender", name)
		}
	}
}

func TestUpstreamFailure(t *testing.T) {
	e := newEnv(t)
	e.sender.err = errors.New("upstream: SECRET")
	w := e.do(t, req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `{"body":"b"}`})
	if w.Code != 502 || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" {
		t.Errorf("got %d %v %q", w.Code, w.Header(), w.Body)
	}
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t)
	push := req{method: "GET", target: "/push/bob?k=" + urlToken + "&body=b"}
	for i, want := range []int{200, 200, 429} {
		if w := e.do(t, push); w.Code != want {
			t.Errorf("request %d: %d, want %d", i, w.Code, want)
		}
	}
	// Denied requests consume nothing, and an unlimited principal is never limited.
	for range 5 {
		e.do(t, req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `{"body":"b"}`})
	}
	if w := e.do(t, req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `{"body":"b"}`}); w.Code != 200 {
		t.Errorf("unlimited principal: %d", w.Code)
	}
}

func TestHealthz(t *testing.T) {
	w := newEnv(t).do(t, req{method: "GET", target: "/healthz"})
	if w.Code != 200 || w.Body.String() != "ok" {
		t.Errorf("got %d %q", w.Code, w.Body)
	}
}

func TestHTTPServerTimeouts(t *testing.T) {
	s := HTTPServer("127.0.0.1:0", http.NotFoundHandler(), 10*time.Second)
	if s.ReadHeaderTimeout <= 0 || s.ReadTimeout <= 0 || s.IdleTimeout <= 0 || s.WriteTimeout <= 10*time.Second {
		t.Errorf("timeouts: %+v", s)
	}
}

func TestHeartbeat(t *testing.T) {
	e := newEnv(t)
	for _, q := range []req{
		{method: "GET", target: "/heartbeat?k=" + urlToken},
		{method: "POST", target: "/heartbeat?k=" + urlToken},
	} {
		if w := e.do(t, q); w.Code != 204 || w.Body.Len() != 0 {
			t.Errorf("%s: got %d %q", q.method, w.Code, w.Body)
		}
	}
	if w := e.do(t, req{method: "PUT", target: "/heartbeat?k=" + urlToken}); w.Code != 405 {
		t.Errorf("PUT: got %d", w.Code)
	}
	// The beat reached the watchdog: no lost alert although the grace period is over.
	if err := e.srv.Watchdog.Check(context.Background(), e.srv.Now()); err != nil || e.sender.keys != nil {
		t.Errorf("alert sent after heartbeat: %v %v", err, e.sender.keys)
	}
	if l := logLines(t, e.log)[0]; l["principal"] != "bob-shortcut" || l["path"] != "/heartbeat" || l["status"] != 204.0 {
		t.Errorf("log line %v", l)
	}
}

func TestHeartbeatNotSeenWithoutBeat(t *testing.T) {
	e := newEnv(t)
	if err := e.srv.Watchdog.Check(context.Background(), e.srv.Now()); err != nil || e.sender.keys == nil {
		t.Errorf("no lost alert: %v", err)
	}
}

func TestHeartbeatAndPushRatesAreSeparate(t *testing.T) {
	e := newEnv(t)
	for range 2 {
		e.do(t, req{method: "GET", target: "/push/bob?k=" + urlToken + "&body=b"})
	}
	if w := e.do(t, req{method: "GET", target: "/push/bob?k=" + urlToken + "&body=b"}); w.Code != 429 {
		t.Fatalf("push quota not used up: %d", w.Code)
	}
	for i, want := range []int{204, 204, 429} {
		if w := e.do(t, req{method: "GET", target: "/heartbeat?k=" + urlToken}); w.Code != want {
			t.Errorf("heartbeat %d: got %d, want %d", i, w.Code, want)
		}
	}
}
