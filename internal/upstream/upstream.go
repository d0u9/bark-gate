// Package upstream is the bark-server client (spec §6). It implements
// push.Sender with bark-server's batch push endpoint.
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

// maxResponse caps how much of a response is read; a batch response holds
// one short entry per device key.
const maxResponse = 1 << 20

// Client sends pushes to one bark-server.
type Client struct {
	endpoint       string
	user, password string
	http           *http.Client
}

// New returns a client for bark-server at baseURL with url_prefix prefix.
// user and password enable basic auth when non-empty.
func New(baseURL, prefix, user, password string, timeout time.Duration) *Client {
	return &Client{
		endpoint: strings.TrimRight(baseURL, "/") + "/" + prefix + "/push",
		user:     user,
		password: password,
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
	body, _ := json.Marshal(payload) // strings only; cannot fail
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return errors.New("upstream: invalid request")
	}
	req.Header.Set("Content-Type", "application/json")
	if c.user != "" {
		req.SetBasicAuth(c.user, c.password)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("upstream: timeout")
		}
		return errors.New("upstream: request failed")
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
