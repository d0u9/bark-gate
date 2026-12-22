// Package upstream is the bark-server client. It implements push.Sender with
// bark-server's batch push endpoint (spec §6), and forwards App channel
// requests (spec §16).
//
// Errors never wrap net/http errors or quote the response: the request URL
// contains upstream.prefix, and the response echoes device keys.
package upstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/d0u9/bark-gate/internal/push"
)

// maxResponse caps how much of a response is read. A batch response holds
// one short entry per device key; ping and register responses are tiny.
const maxResponse = 1 << 20

// Client talks to one bark-server.
type Client struct {
	base string // upstream URL plus the prefix, if any

	user, password string
	http           *http.Client
}

// Options are a Client's optional settings.
type Options struct {
	Prefix         string // bark-server's url_prefix; empty means none
	User, Password string // basic auth, used when User is not empty
}

// New returns a client for bark-server at baseURL. timeout bounds each
// request.
func New(baseURL string, timeout time.Duration, opt Options) *Client {
	base := strings.TrimRight(baseURL, "/")
	if opt.Prefix != "" {
		base += "/" + opt.Prefix
	}
	return &Client{
		base:     base,
		user:     opt.User,
		password: opt.Password,
		http: &http.Client{
			Transport: transport(),
			Timeout:   timeout,
			// A redirect would resend the request elsewhere; treat it as a failure.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// maxIdle is how many idle connections to bark-server are kept. The default
// of 2 makes concurrent pushes dial a new connection each, which piles up
// TIME_WAIT sockets and stalls connects under load.
const maxIdle = 64

// transport ignores HTTP_PROXY and HTTPS_PROXY: bark-server is on the same
// host or network, and a proxy would see the prefix, device keys and basic
// auth password in plain HTTP.
func transport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	t.MaxIdleConns = maxIdle
	t.MaxIdleConnsPerHost = maxIdle
	return t
}

// Send pushes m to deviceKeys in one batch request. It succeeds only if
// bark-server accepted every key.
func (c *Client) Send(ctx context.Context, deviceKeys []string, m push.Message) error {
	payload := map[string]any{"device_keys": deviceKeys, "body": m.Body}
	if m.Title != "" {
		payload["title"] = m.Title
	}
	if m.Subtitle != "" {
		payload["subtitle"] = m.Subtitle
	}
	for k, v := range m.Set {
		payload[k] = v
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return errors.New("upstream: encoding the request failed")
	}
	resp, err := c.do(ctx, http.MethodPost, "/push", body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upstream: HTTP status %d", resp.StatusCode)
	}

	var result struct {
		Code int
		Data []struct{ Code int }
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&result) != nil {
		return errors.New("upstream: response is not JSON")
	}
	if result.Code != http.StatusOK {
		return fmt.Errorf("upstream: response code %d", result.Code)
	}
	if len(result.Data) != len(deviceKeys) {
		return fmt.Errorf("upstream: %d results for %d device keys", len(result.Data), len(deviceKeys))
	}
	rejected := 0
	for _, d := range result.Data {
		if d.Code != http.StatusOK {
			rejected++
		}
	}
	switch rejected {
	case 0:
		return nil
	case len(deviceKeys):
		return errors.New("upstream: every device key rejected the push")
	}
	// bark-server already delivered to the other keys.
	return fmt.Errorf("upstream: %w", push.ErrPartial)
}

// do sends one request to bark-server at path, which is appended to the
// upstream URL and prefix, with jsonBody as a JSON body unless it is nil.
// Errors are rebuilt so they never contain the URL.
func (c *Client) do(ctx context.Context, method, path string, jsonBody []byte) (*http.Response, error) {
	var body io.Reader
	if jsonBody != nil {
		body = bytes.NewReader(jsonBody)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, errors.New("upstream: invalid request")
	}
	if jsonBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("upstream: timeout")
		}
		return nil, errors.New("upstream: request failed")
	}
	return resp, nil
}

// Forward sends GET /<path>?<rawQuery> to bark-server for the App channel and
// returns bark-server's status, Content-Type and body unchanged (spec §16).
// The caller decides which paths may be forwarded. A body over 1 MiB is an
// error.
func (c *Client) Forward(ctx context.Context, path, rawQuery string) (status int, contentType string, body []byte, err error) {
	target := "/" + path
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	resp, err := c.do(ctx, http.MethodGet, target, nil)
	if err != nil {
		return 0, "", nil, err
	}
	defer resp.Body.Close()
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxResponse+1))
	if err != nil {
		return 0, "", nil, errors.New("upstream: reading response failed")
	}
	if len(body) > maxResponse {
		return 0, "", nil, errors.New("upstream: response too large")
	}
	return resp.StatusCode, resp.Header.Get("Content-Type"), body, nil
}
