// Package server is bark-gate's HTTP interface (spec §4, §9).
//
// Routing is done by hand on the path alone: ServeMux would answer 405 or
// redirect before authentication, and its 404 has a body.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/d0u9/bark-gate/internal/access"
	"github.com/d0u9/bark-gate/internal/push"
	"github.com/d0u9/bark-gate/internal/ratelimit"
	"github.com/d0u9/bark-gate/internal/watchdog"
)

// maxBody is the request body limit (spec §4).
const maxBody = 16 << 10

// maxHeader caps the request line and headers. The largest legitimate
// request, a url-mode GET push with a full body, needs about 11 KiB; the
// default of 1 MiB would let unauthenticated clients send megabyte tokens.
const maxHeader = 64 << 10

// Options are a Server's dependencies.
type Options struct {
	TitlePrefixes map[string]string
	Directory     *access.Directory
	Limits        push.Limits
	Sender        push.Sender
	Rates         map[string]ratelimit.Rate // by principal; absent means no limit
	Watchdog      *watchdog.Watchdog
	Forwarder     Forwarder      // App channel upstream (spec §16)
	AppRate       ratelimit.Rate // App channel global rate; unused while it is disabled
	Logger        *slog.Logger
	Now           func() time.Time
}

// Forwarder sends an App channel request to bark-server and returns its
// response unchanged. upstream.Client implements it.
type Forwarder interface {
	Forward(ctx context.Context, path, rawQuery string) (status int, contentType string, body []byte, err error)
}

// Server handles HTTP requests. Create it with New.
type Server struct {
	Options
	// Pushes and heartbeats have separate buckets at the same rate (spec §8).
	pushBuckets, beatBuckets map[string]*ratelimit.Bucket
	appBucket                *ratelimit.Bucket
}

// New returns a Server.
func New(o Options) *Server {
	s := &Server{Options: o, pushBuckets: map[string]*ratelimit.Bucket{}, beatBuckets: map[string]*ratelimit.Bucket{},
		appBucket: ratelimit.NewBucket(o.AppRate)}
	for name, r := range o.Rates {
		s.pushBuckets[name] = ratelimit.NewBucket(r)
		s.beatBuckets[name] = ratelimit.NewBucket(r)
	}
	return s
}

// HTTPServer wraps h with the timeouts and header limit spec §9 requires.
// Writes may last as long as one upstream request plus a margin. net/http's
// own errors go to logger, so every log line stays JSON.
func HTTPServer(h http.Handler, upstreamTimeout time.Duration, logger *slog.Logger) *http.Server {
	return &http.Server{
		Handler:           h,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      upstreamTimeout + 10*time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    maxHeader,
	}
}

// reply is a handler's outcome. Every response is written by ServeHTTP, so
// all of them share headers and logging.
type reply struct {
	status      int
	body        string
	contentType string
	principal   string // empty unless authorized
	audience    string
	dropped     int
}

// denied is the one response for every authentication and ACL failure.
var denied = reply{status: http.StatusNotFound}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := s.Now()
	var rep reply
	// The path is logged only for known routes (spec §9). Other paths can hold
	// secrets: old links call bark-server's /<device_key>/... routes.
	path, logged := r.URL.Path, r.URL.Path
	switch {
	case path == "/healthz":
		rep = reply{status: http.StatusOK, body: "ok", contentType: "text/plain; charset=utf-8"}
	case path == "/heartbeat":
		rep = s.heartbeat(r)
	case strings.HasPrefix(path, "/push/"):
		rep = s.push(r, strings.TrimPrefix(path, "/push/"))
	case strings.HasPrefix(path, "/app/"):
		key, appPath, _ := strings.Cut(strings.TrimPrefix(path, "/app/"), "/")
		rep = s.app(r, key, appPath)
		// The key is in the path; other App channel paths can hold device keys.
		if !appAllowed(appPath) {
			appPath = "<redacted>"
		}
		logged = "/app/<redacted>/" + appPath
	default:
		rep, logged = denied, "<other>"
	}

	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if rep.contentType != "" {
		h.Set("Content-Type", rep.contentType)
	} else {
		h["Content-Type"] = nil // no sniffing: App channel bodies pass unchanged
	}
	w.WriteHeader(rep.status)
	io.WriteString(w, rep.body)

	// Path only: the query can hold the token and push content.
	s.Logger.Info("request", "principal", rep.principal, "audience", rep.audience,
		"method", r.Method, "path", logged, "status", rep.status,
		"duration_ms", milliseconds(s.Now().Sub(start)), "dropped", rep.dropped)
}

// methodAllowed applies the per-via method rules (spec §4).
func methodAllowed(method string, via access.Via) bool {
	return method == http.MethodPost || method == http.MethodGet && via == access.ViaURL
}

// credential extracts the token. Exactly one of the Authorization header
// and the query parameter k must be present, once.
func credential(r *http.Request) (access.Credential, url.Values, bool) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return access.Credential{}, nil, false
	}
	header, hasHeader := r.Header["Authorization"]
	k, hasK := query["k"]
	switch {
	case hasHeader && !hasK && len(header) == 1:
		token, ok := strings.CutPrefix(header[0], "Bearer ")
		return access.Credential{Token: token, Via: access.ViaHeader}, query, ok
	case hasK && !hasHeader && len(k) == 1:
		return access.Credential{Token: k[0], Via: access.ViaURL}, query, true
	}
	return access.Credential{}, nil, false
}

func (s *Server) heartbeat(r *http.Request) reply {
	cred, _, found := credential(r)
	if !found {
		return denied
	}
	grant, allowed := s.Directory.Heartbeat(cred)
	if !allowed {
		return denied
	}
	rep := reply{principal: grant.Principal}
	switch {
	case !methodAllowed(r.Method, cred.Via):
		rep.status = http.StatusMethodNotAllowed
	case !s.beatBuckets[grant.Principal].Allow(s.Now()):
		rep.status = http.StatusTooManyRequests
	default:
		s.Watchdog.Beat(grant.Principal, s.Now())
		rep.status = http.StatusNoContent
	}
	return rep
}

func (s *Server) push(r *http.Request, audience string) reply {
	cred, query, found := credential(r)
	if !found {
		return denied
	}
	grant, allowed := s.Directory.Push(cred, audience)
	if !allowed {
		return denied
	}
	rep := reply{principal: grant.Principal, audience: audience}
	fail := func(status int) reply { rep.status = status; return rep }

	if !methodAllowed(r.Method, cred.Via) {
		return fail(http.StatusMethodNotAllowed)
	}
	if !s.pushBuckets[grant.Principal].Allow(s.Now()) {
		return fail(http.StatusTooManyRequests)
	}
	input, status := decode(r, query)
	if status != 0 {
		return fail(status)
	}
	msg, dropped, err := push.Build(input, s.Limits, grant.Set)
	rep.dropped = dropped
	if err != nil {
		return fail(http.StatusBadRequest)
	}
	if s.Sender.Send(r.Context(), grant.Keys, msg.WithTitlePrefix(s.TitlePrefixes[audience])) != nil {
		return fail(http.StatusBadGateway)
	}
	rep.status, rep.body, rep.contentType = http.StatusOK, `{"ok":true}`, "application/json"
	return rep
}

// decode reads the sender's fields: the query for GET, a JSON object for
// POST. A non-zero status is the error response.
func decode(r *http.Request, query url.Values) (map[string]any, int) {
	if r.Method == http.MethodGet {
		input := map[string]any{}
		for k, v := range query {
			if k != "k" {
				input[k] = v[0]
			}
		}
		return input, 0
	}
	body, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, maxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return nil, http.StatusRequestEntityTooLarge
		}
		return nil, http.StatusBadRequest
	}
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return nil, http.StatusUnsupportedMediaType
	}
	var input map[string]any
	if json.Unmarshal(body, &input) != nil || input == nil {
		return nil, http.StatusBadRequest
	}
	return input, 0
}

// milliseconds rounds d to two decimals; local requests often take less than
// a millisecond, so whole numbers would all read 0.
func milliseconds(d time.Duration) float64 {
	return math.Round(float64(d)/float64(time.Millisecond)*100) / 100
}

// appAllowed reports whether path is on the App channel allowlist (spec §16).
func appAllowed(path string) bool {
	return path == "ping" || path == "register"
}

// app handles /app/<key>/<path> (spec §16): the key, then the allowlist,
// then the global rate, then forwarding with bark-server's response passed
// through unchanged.
func (s *Server) app(r *http.Request, key, path string) reply {
	if !s.Directory.App(key) {
		return denied
	}
	if r.Method != http.MethodGet || !appAllowed(path) {
		return denied
	}
	if !s.appBucket.Allow(s.Now()) {
		return reply{status: http.StatusTooManyRequests}
	}
	status, contentType, body, err := s.Forwarder.Forward(r.Context(), path, r.URL.RawQuery)
	// Only final status codes pass through: WriteHeader panics outside
	// 100-999, and a 1xx would not end the response.
	if err != nil || status < 200 || status > 599 {
		return reply{status: http.StatusBadGateway}
	}
	return reply{status: status, contentType: contentType, body: string(body)}
}
