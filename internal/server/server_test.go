package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/access"
	"github.com/d0u9/bark-gate/internal/barktest"
	"github.com/d0u9/bark-gate/internal/push"
	"github.com/d0u9/bark-gate/internal/ratelimit"
	"github.com/d0u9/bark-gate/internal/watchdog"
)

const (
	hdrToken = "EXAMPLETOKENHEADER0000000000000000"
	urlToken = "EXAMPLETOKENURL00000000000000000000"
)

// secrets must never appear in a log line or a response.
var secrets = []string{"EXAMPLETOKEN", "EXAMPLEDEVICEKEY", "EXAMPLEPREFIX", "EXAMPLEAPPKEY", "SECRET"}

const appKey = "EXAMPLEAPPKEY0000000000000000000"

type env struct {
	srv       *Server
	sender    *barktest.Sender
	forwarder *barktest.Forwarder
	log       *barktest.Log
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
	}, appKey)
	if err != nil {
		t.Fatal(err)
	}
	logger, capture := barktest.NewLog(t, secrets...)
	sender := &barktest.Sender{}
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	// bob-shortcut's grace period has already run out at now.
	wd, _ := watchdog.New([]watchdog.Target{{Principal: "bob-shortcut", Timeout: 10 * time.Minute,
		Deliveries: []push.Delivery{{Keys: []string{"EXAMPLEDEVICEKEY3"}}}}}, sender, now.Add(-20*time.Minute), watchdog.Options{})
	forwarder := &barktest.Forwarder{}
	srv := New(dir, sender, wd, forwarder, func() time.Time { return now }, Options{Logger: logger,
		Rates:   map[string]ratelimit.Rate{"bob-shortcut": {N: 2, Per: time.Minute}},
		AppRate: ratelimit.Rate{N: 2, Per: time.Minute}})
	return env{srv, sender, forwarder, capture}
}

// last returns the most recent send, or the zero value.
func (e env) last() barktest.Sent {
	all := e.sender.All()
	if len(all) == 0 {
		return barktest.Sent{}
	}
	return all[len(all)-1]
}

type req struct {
	method, target, auth, contentType, body string
	query                                   string // raw query, for one that a target cannot hold
}

func (e env) do(t *testing.T, q req) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(q.method, q.target, strings.NewReader(q.body))
	if q.query != "" {
		r.URL.RawQuery = q.query
	}
	if q.auth != "" {
		r.Header.Set("Authorization", q.auth)
	}
	if q.contentType != "" {
		r.Header.Set("Content-Type", q.contentType)
	}
	w := httptest.NewRecorder()
	e.srv.ServeHTTP(w, r)
	if w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("%s %s: missing Cache-Control: no-store or X-Content-Type-Options: nosniff", q.method, q.target)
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
		"heartbeat no credential": {method: "POST", target: "/heartbeat"},
		"heartbeat not allowed":   {method: "POST", target: "/heartbeat", auth: bearer},
		"heartbeat wrong via":     {method: "POST", target: "/heartbeat", auth: "Bearer " + urlToken},
		"heartbeat both":          {method: "GET", target: "/heartbeat?k=" + urlToken, auth: bearer},
		"heartbeat subpath":       {method: "GET", target: "/heartbeat/x?k=" + urlToken},
		"app wrong key":           {method: "GET", target: "/app/EXAMPLEAPPKEYWRONG00000000000000/ping"},
		"app wrong key register":  {method: "GET", target: "/app/EXAMPLEAPPKEYWRONG00000000000000/register?devicetoken=SECRET"},
		"app wrong key push":      {method: "POST", target: "/app/EXAMPLEAPPKEYWRONG00000000000000/push", contentType: json_, body: `{"body":"b"}`},
		"app no key":              {method: "GET", target: "/app/"},
		"app no path":             {method: "GET", target: "/app/" + appKey},
		"app empty path":          {method: "GET", target: "/app/" + appKey + "/"},
		"app push":                {method: "POST", target: "/app/" + appKey + "/push", contentType: json_, body: `{"device_key":"EXAMPLEDEVICEKEY1","body":"b"}`},
		"app device key route":    {method: "GET", target: "/app/" + appKey + "/EXAMPLEDEVICEKEY1/title/body"},
		"app register check":      {method: "GET", target: "/app/" + appKey + "/register/EXAMPLEDEVICEKEY1"},
		"app healthz":             {method: "GET", target: "/app/" + appKey + "/healthz"},
		"app info":                {method: "GET", target: "/app/" + appKey + "/info"},
		"app mcp":                 {method: "POST", target: "/app/" + appKey + "/mcp"},
		"app ping slash":          {method: "GET", target: "/app/" + appKey + "/ping/"},
		"app double slash":        {method: "GET", target: "/app/" + appKey + "//ping"},
		"app POST register":       {method: "POST", target: "/app/" + appKey + "/register?devicetoken=SECRET"},
		"app HEAD ping":           {method: "HEAD", target: "/app/" + appKey + "/ping"},
		"app key in query":        {method: "GET", target: "/app/ping?k=" + appKey},
		"app upper case":          {method: "GET", target: "/APP/" + appKey + "/ping"},
		"device key route":        {method: "GET", target: "/EXAMPLEDEVICEKEY1/title/body"},
	}
	for name, q := range cases {
		w := e.do(t, q)
		if w.Code != ref.Code || w.Body.String() != ref.Body.String() || !reflect.DeepEqual(w.Header(), ref.Header()) {
			t.Errorf("%s: got %d %v %q, want %d %v %q", name, w.Code, w.Header(), w.Body, ref.Code, ref.Header(), ref.Body)
		}
	}
	if e.last().Keys != nil {
		t.Error("a denied request reached the sender")
	}
	if calls := e.forwarder.Calls(); calls != nil {
		t.Errorf("a denied request was forwarded: %v", calls)
	}
}

func TestPushHeader(t *testing.T) {
	e := newEnv(t)
	w := e.do(t, req{method: "POST", target: "/push/alice", auth: bearer, contentType: "application/json; charset=utf-8",
		body: `{"title":"t","body":"b","level":"critical","group":"x","device_keys":["SECRETKEY"],"device_key":"SECRETKEY"}`})
	if w.Code != 200 || w.Body.String() != `{"ok":true}` || w.Header().Get("Content-Type") != json_ {
		t.Fatalf("got %d %v %q", w.Code, w.Header(), w.Body)
	}
	if want := []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"}; !reflect.DeepEqual(e.last().Keys, want) {
		t.Errorf("keys %v", e.last().Keys)
	}
	want := push.Message{Title: "t", Body: "b", Set: push.Set{"level": "timeSensitive", "group": "monitor"}}
	if !reflect.DeepEqual(e.last().Msg, want) {
		t.Errorf("message %+v", e.last().Msg)
	}
	l := e.log.Lines(t)[0]
	if l["principal"] != "host-a-monitor" || l["audience"] != "alice" || l["path"] != "/push/alice" ||
		l["method"] != "POST" || l["status"] != 200.0 || l["dropped"] != 4.0 || l["duration_ms"] != 0.0 {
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
	if want := (push.Message{Title: "中文 标题", Body: "a+b"}); !reflect.DeepEqual(e.last().Msg, want) {
		t.Errorf("GET message %+v", e.last().Msg)
	}
	if want := []string{"EXAMPLEDEVICEKEY3"}; !reflect.DeepEqual(e.last().Keys, want) {
		t.Errorf("keys %v", e.last().Keys)
	}
	// "+" in a query means a space (spec §14).
	e.do(t, req{method: "GET", target: "/push/bob?k=" + urlToken + "&body=a+b%2Bc"})
	if e.last().Msg.Body != "a b+c" {
		t.Errorf("plus decoding: %q", e.last().Msg.Body)
	}
	if l := e.log.Lines(t)[0]; l["path"] != "/push/bob" {
		t.Errorf("log path %v", l["path"])
	}
}

func TestPushURLPost(t *testing.T) {
	e := newEnv(t)
	w := e.do(t, req{method: "POST", target: "/push/bob?k=" + urlToken + "&title=SECRETquery", contentType: json_, body: `{"body":"b"}`})
	if w.Code != 200 || e.last().Msg.Body != "b" || e.last().Msg.Title != "" {
		t.Errorf("got %d %+v", w.Code, e.last().Msg)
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
		if e.last().Keys != nil {
			t.Errorf("%s: reached the sender", name)
		}
	}
}

// checkFailureLogged checks that the only record is a WARN with the reason.
func checkFailureLogged(t *testing.T, e env) {
	t.Helper()
	lines := e.log.Lines(t)
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["msg"] != "request" || lines[0]["error"] != "upstream: timeout" {
		t.Errorf("log %v, want one WARN request with the error", lines)
	}
}

func TestUpstreamFailure(t *testing.T) {
	e := newEnv(t)
	e.sender.SetErr(errors.New("upstream: timeout"))
	w := e.do(t, req{method: "POST", target: "/push/alice", auth: bearer, contentType: json_, body: `{"body":"b"}`})
	if w.Code != 502 || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" {
		t.Errorf("got %d %v %q", w.Code, w.Header(), w.Body)
	}
	checkFailureLogged(t, e)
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
	logger, _ := barktest.NewLog(t)
	s := HTTPServer(http.NotFoundHandler(), 10*time.Second, logger)
	if s.ReadHeaderTimeout <= 0 || s.ReadTimeout <= 0 || s.IdleTimeout <= 0 || s.WriteTimeout <= 10*time.Second || s.ErrorLog == nil ||
		s.MaxHeaderBytes != 64<<10 {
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
	if e.srv.watchdog.Check(context.Background(), e.srv.now()); e.last().Keys != nil {
		t.Errorf("alert sent after heartbeat: %v", e.last().Keys)
	}
	if l := e.log.Lines(t)[0]; l["principal"] != "bob-shortcut" || l["path"] != "/heartbeat" || l["status"] != 204.0 {
		t.Errorf("log line %v", l)
	}
}

func TestHeartbeatNotSeenWithoutBeat(t *testing.T) {
	e := newEnv(t)
	if e.srv.watchdog.Check(context.Background(), e.srv.now()); e.last().Keys == nil {
		t.Error("no lost alert")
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

func TestMilliseconds(t *testing.T) {
	for d, want := range map[time.Duration]float64{
		0: 0, 5 * time.Microsecond: 0.01, 12345678 * time.Nanosecond: 12.35, 2 * time.Second: 2000,
	} {
		if got := milliseconds(d); got != want {
			t.Errorf("%v: got %v, want %v", d, got, want)
		}
	}
}

func TestApp(t *testing.T) {
	e := newEnv(t)
	for _, target := range []string{"/app/" + appKey + "/ping", "/app/" + appKey + "/register?devicetoken=SECRETTOKEN&key=EXAMPLEDEVICEKEY1&device_type=ios"} {
		w := e.do(t, req{method: "GET", target: target})
		if w.Code != 200 || w.Header().Get("Content-Type") != "application/json" ||
			w.Body.String() != `{"code":200,"message":"`+barktest.Marker+`"}` {
			t.Errorf("%s: got %d %v %q", target, w.Code, w.Header(), w.Body)
		}
	}
	want := []string{"ping?", "register?devicetoken=SECRETTOKEN&key=EXAMPLEDEVICEKEY1&device_type=ios"}
	if got := e.forwarder.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("forwarded %q", got)
	}
	if w := e.do(t, req{method: "GET", target: "/app/" + appKey + "/ping"}); w.Code != 429 || w.Body.Len() != 0 {
		t.Errorf("over app.rate: %d %q", w.Code, w.Body)
	}
	lines := e.log.Lines(t)
	for i, want := range []string{"/app/<redacted>/ping", "/app/<redacted>/register", "/app/<redacted>/ping"} {
		if l := lines[i]; l["path"] != want || l["principal"] != "" {
			t.Errorf("log line %d: %v", i, l)
		}
	}
	if strings.Contains(e.log.String(), barktest.Marker) {
		t.Error("upstream response logged")
	}
}

func TestAppUpstreamFailure(t *testing.T) {
	e := newEnv(t)
	e.forwarder.SetErr(errors.New("upstream: timeout"))
	w := e.do(t, req{method: "GET", target: "/app/" + appKey + "/ping"})
	if w.Code != 502 || w.Body.Len() != 0 || w.Header().Get("Content-Type") != "" {
		t.Errorf("got %d %v %q", w.Code, w.Header(), w.Body)
	}
	checkFailureLogged(t, e)
}

func TestAppDisabled(t *testing.T) {
	e := newEnv(t)
	ref := e.do(t, req{method: "GET", target: "/nothing-here"})
	disabled, err := access.New(nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	e.srv.directory = disabled
	for _, target := range []string{"/app//ping", "/app/" + appKey + "/ping"} {
		w := e.do(t, req{method: "GET", target: target})
		if w.Code != ref.Code || w.Body.Len() != 0 || !reflect.DeepEqual(w.Header(), ref.Header()) {
			t.Errorf("%s: got %d %v", target, w.Code, w.Header())
		}
	}
	if e.forwarder.Calls() != nil {
		t.Error("disabled channel forwarded")
	}
}

// Paths are logged only for known routes; App channel keys and device keys
// in paths never reach the log.
func TestLoggedPath(t *testing.T) {
	cases := []struct{ target, want string }{
		{"/push/alice", "/push/alice"},
		{"/heartbeat", "/heartbeat"},
		{"/healthz", "/healthz"},
		{"/app/" + appKey + "/ping", "/app/<redacted>/ping"},
		{"/app/" + appKey + "/register?devicetoken=SECRET", "/app/<redacted>/register"},
		{"/app/" + appKey + "/EXAMPLEDEVICEKEY1/title", "/app/<redacted>/<redacted>"},
		{"/app/" + appKey, "/app/<redacted>/<redacted>"},
		{"/app/", "/app/<redacted>/<redacted>"},
		{"/APP/" + appKey + "/ping", "<other>"},
		{"/EXAMPLEDEVICEKEY1/title/body", "<other>"},
		{"/heartbeat/x", "<other>"},
		{"/", "<other>"},
	}
	e := newEnv(t)
	for _, c := range cases {
		e.do(t, req{method: "GET", target: c.target})
	}
	for i, l := range e.log.Lines(t) {
		if l["path"] != cases[i].want {
			t.Errorf("%s: logged %v, want %s", cases[i].target, l["path"], cases[i].want)
		}
	}
}

// Only final status codes from bark-server pass through.
func TestAppOddUpstreamStatus(t *testing.T) {
	for _, status := range []int{101, 199, 600, 1000} {
		e := newEnv(t)
		e.forwarder.SetResponse(status, "application/json", []byte(barktest.Marker))
		w := e.do(t, req{method: "GET", target: "/app/" + appKey + "/ping"})
		if w.Code != 502 || w.Body.Len() != 0 {
			t.Errorf("upstream %d: got %d %q", status, w.Code, w.Body)
		}
	}
}

// bark-server's response without a Content-Type passes through without one;
// net/http must not guess.
func TestAppNoContentType(t *testing.T) {
	e := newEnv(t)
	e.forwarder.SetResponse(http.StatusBadRequest, "", []byte(`{"code":400}`))
	w := e.do(t, req{method: "GET", target: "/app/" + appKey + "/register"})
	if w.Code != 400 || w.Body.String() != `{"code":400}` {
		t.Errorf("got %d %q", w.Code, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "" {
		t.Errorf("Content-Type set to %q", ct)
	}
}

// The header limit lets the largest legitimate request through and stops
// oversized ones before any handler runs.
func TestHeaderLimit(t *testing.T) {
	e := newEnv(t)
	ts := httptest.NewUnstartedServer(e.srv)
	logger, _ := barktest.NewLog(t, secrets...)
	ts.Config = HTTPServer(e.srv, time.Second, logger)
	ts.Start()
	defer ts.Close()

	q := url.Values{"k": {urlToken}, "title": {strings.Repeat("中", 85)}, "subtitle": {strings.Repeat("中", 85)},
		"body": {strings.Repeat("中", 1024)}} // each field at its UTF-8 byte limit, percent-encoded
	resp, err := http.Get(ts.URL + "/push/bob?" + q.Encode())
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("largest url push: %v %v", resp, err)
	}
	resp.Body.Close()

	r, _ := http.NewRequest("GET", ts.URL+"/healthz", nil)
	// net/http allows a few KiB over MaxHeaderBytes, more on a reused
	// connection, so test well above the limit.
	r.Header.Set("X-Filler", strings.Repeat("x", 200<<10))
	resp, err = http.DefaultClient.Do(r)
	if err != nil || resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge {
		t.Fatalf("oversized header: %v %v", resp, err)
	}
	resp.Body.Close()
}

func TestAudienceTitlePrefix(t *testing.T) {
	e := newEnv(t)
	e.srv.opt.TitlePrefixes = map[string]string{"alice": "🔧"}
	for _, tc := range []struct {
		path, token, title string
	}{
		{"/push/alice", bearer, "🔧 Summary"},
		{"/push/bob?k=" + urlToken, "", "Summary"},
	} {
		w := e.do(t, req{method: "POST", target: tc.path, auth: tc.token, contentType: json_,
			body: `{"title":"Summary","body":"Details"}`})
		if msg := e.last().Msg; w.Code != 200 || msg.Title != tc.title || msg.Body != "Details" {
			t.Errorf("status %d, message %+v", w.Code, msg)
		}
	}
}

// Whatever a client sends, a request must not panic or leak a secret, and one
// without a valid token must get the denial and send nothing.
func FuzzRequest(f *testing.F) {
	f.Add(true, "", bearer, json_, `{"title":"t","body":"b","level":"critical"}`)
	f.Add(true, "k="+urlToken, "", json_+"; charset=utf-8", `{"body":1}`)
	f.Add(false, "k="+urlToken+"&title=t&body=%E4%BD%A0", "", "", "")
	f.Add(false, "k="+urlToken+"&k=x", "Bearer ", "", "")
	f.Add(true, "k=%zz", bearer, "text/plain", "[")
	f.Fuzz(func(t *testing.T, post bool, query, auth, contentType, body string) {
		e := newEnv(t)
		method := http.MethodGet
		if post {
			method = http.MethodPost
		}
		values, err := url.ParseQuery(query)
		hasToken := err == nil && (auth == bearer || slices.Contains(values["k"], urlToken))
		for _, path := range []string{"/push/alice", "/push/bob", "/heartbeat"} {
			w := e.do(t, req{method, path, auth, contentType, body, query})
			if !hasToken && (w.Code != http.StatusNotFound || w.Body.Len() != 0) {
				t.Errorf("%s without a valid token: %d %q", path, w.Code, w.Body)
			}
		}
		if !hasToken && len(e.sender.All()) != 0 {
			t.Error("push sent without a valid token")
		}
	})
}
