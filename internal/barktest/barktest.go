// Package barktest provides test doubles: a fake bark-server, a recording
// push.Sender, a fake App channel forwarder and a logger that fails tests on
// leaked secrets. Only test files may import it.
package barktest

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/d0u9/bark-gate/internal/push"
)

// Marker is in every fake bark-server response. It must never reach a
// client or a log.
const Marker = "UPSTREAMMARKER"

// Batch writes bark-server's batch push response (spec §6, verified against
// bark-server v2.4.0) with one entry per code. Entries echo device keys and
// carry Marker, as the real response echoes keys and APNs errors.
func Batch(w http.ResponseWriter, codes ...int) {
	var data []string
	for i, c := range codes {
		data = append(data, fmt.Sprintf(`{"code":%d,"device_key":"EXAMPLEDEVICEKEY%d","message":"%s"}`, c, i+1, Marker))
	}
	fmt.Fprintf(w, `{"code":200,"message":"success %s","timestamp":1700000000,"data":[%s]}`, Marker, strings.Join(data, ","))
}

// Server is a fake bark-server. It accepts every well-formed batch push to
// [/<prefix>]/push and records the request bodies, answers GET ping, and
// answers GET register like bark-server, recording the queries.
type Server struct {
	*httptest.Server
	mu            sync.Mutex
	requests      []map[string]any
	registrations []url.Values
}

// NewServer starts a fake bark-server, closed when the test ends. prefix may
// be empty. If user is not empty, requests must carry that basic auth.
func NewServer(t testing.TB, prefix, user, password string) *Server {
	root := ""
	if prefix != "" {
		root = "/" + prefix
	}
	s := &Server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, hasAuth := r.BasicAuth()
		authOK := hasAuth == (user != "") && u == user && p == password
		switch {
		case authOK && r.Method == http.MethodPost && r.URL.Path == root+"/push" && r.URL.RawQuery == "" &&
			r.Header.Get("Content-Type") == "application/json":
			var raw map[string]any
			json.NewDecoder(r.Body).Decode(&raw)
			keys, isArray := raw["device_keys"].([]any)
			if !isArray {
				break
			}
			s.mu.Lock()
			s.requests = append(s.requests, raw)
			s.mu.Unlock()
			Batch(w, slices.Repeat([]int{http.StatusOK}, len(keys))...)
			return
		case authOK && r.Method == http.MethodGet && r.URL.Path == root+"/ping":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"code":200,"message":"pong %s","timestamp":1700000000}`, Marker)
			return
		case authOK && r.Method == http.MethodGet && r.URL.Path == root+"/register":
			s.register(w, r.URL.Query())
			return
		}
		t.Errorf("fake bark-server: unexpected request %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(s.Close)
	return s
}

// register answers like bark-server's GET /register: the token is required,
// the key is kept if given and invented otherwise, and the response echoes
// both.
func (s *Server) register(w http.ResponseWriter, q url.Values) {
	s.mu.Lock()
	s.registrations = append(s.registrations, q)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	token := cmp.Or(q.Get("device_token"), q.Get("devicetoken"))
	if token == "" {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"code":400,"message":"device token is empty %s","timestamp":1700000000}`, Marker)
		return
	}
	key := cmp.Or(q.Get("device_key"), q.Get("key"), "EXAMPLEDEVICEKEYNEW")
	data, _ := json.Marshal(map[string]any{"code": 200, "message": "success " + Marker, "timestamp": 1700000000,
		"data": map[string]string{"key": key, "device_key": key, "device_token": token, "device_type": cmp.Or(q.Get("device_type"), "ios")}})
	w.Write(data)
}

// Registrations returns the queries of the register requests received so far.
func (s *Server) Registrations() []url.Values {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]url.Values(nil), s.registrations...)
}

// Requests returns the decoded bodies received so far.
func (s *Server) Requests() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.requests...)
}

// Sent is one call to Sender.Send.
type Sent struct {
	Keys []string
	Msg  push.Message
}

// Sender is a push.Sender that records successful sends. After SetErr with
// a non-nil error, Send fails with it and records nothing.
type Sender struct {
	mu   sync.Mutex
	err  error
	keys map[string][]error // the outcomes of the next sends to each key
	sent []Sent
}

// Send implements push.Sender.
func (s *Sender) Send(_ context.Context, keys []string, m push.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	for _, k := range keys {
		errs := s.keys[k]
		if len(errs) > 1 {
			s.keys[k] = errs[1:]
		}
		if len(errs) > 0 && errs[0] != nil {
			return errs[0]
		}
	}
	s.sent = append(s.sent, Sent{keys, m})
	return nil
}

// SetErr sets the error later sends fail with; nil makes them succeed.
func (s *Sender) SetErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

// SetKeyErr sets the outcomes of later sends to key, one per send; the last
// one repeats, and nil is a success.
func (s *Sender) SetKeyErr(key string, errs ...error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil {
		s.keys = map[string][]error{}
	}
	s.keys[key] = errs
}

// All returns every recorded send.
func (s *Sender) All() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Sent(nil), s.sent...)
}

// Log collects JSON log output for a test.
type Log struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

// NewLog returns the logger every test logs through. When the test ends it
// fails the test if any of secrets appears in the output.
func NewLog(t testing.TB, secrets ...string) (*slog.Logger, *Log) {
	l := &Log{}
	t.Cleanup(func() {
		out := l.String()
		for _, s := range secrets {
			if strings.Contains(out, s) {
				t.Errorf("log contains %s:\n%s", s, out)
			}
		}
	})
	return slog.New(slog.NewJSONHandler(l, nil)), l
}

// Write appends handler output; it is safe for concurrent use.
func (l *Log) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// String returns everything logged so far.
func (l *Log) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// Lines decodes every log line.
func (l *Log) Lines(t testing.TB) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not JSON: %v", err)
		}
		out = append(out, m)
	}
	return out
}

// Forwarder stands in for the App channel upstream (server.Forwarder). It
// records each forwarded path and query. By default it answers 200 with a
// JSON body carrying Marker, as bark-server's ping does; SetResponse changes
// the answer, and after SetErr with a non-nil error it fails with it.
type Forwarder struct {
	mu          sync.Mutex
	err         error
	calls       []string
	status      int
	contentType string
	body        []byte
}

// Forward implements server.Forwarder.
func (f *Forwarder) Forward(_ context.Context, path, rawQuery string) (int, string, []byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, path+"?"+rawQuery)
	if f.err != nil {
		return 0, "", nil, f.err
	}
	if f.status == 0 {
		return http.StatusOK, "application/json", []byte(`{"code":200,"message":"` + Marker + `"}`), nil
	}
	return f.status, f.contentType, f.body, nil
}

// SetResponse sets what later forwards return.
func (f *Forwarder) SetResponse(status int, contentType string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.contentType, f.body = status, contentType, body
}

// SetErr sets the error later forwards fail with; nil makes them succeed.
func (f *Forwarder) SetErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// Calls returns every forwarded "path?query".
func (f *Forwarder) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}
