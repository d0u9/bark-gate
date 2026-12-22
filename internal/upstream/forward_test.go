package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/barktest"
	"github.com/d0u9/bark-gate/internal/push"
)

func TestSendWithoutPrefix(t *testing.T) {
	bark := barktest.NewServer(t, "", "", "")
	if err := New(bark.URL, time.Second, Options{}).Send(context.Background(), keys, push.Message{Body: "b"}); err != nil {
		t.Fatal(err)
	}
	if len(bark.Requests()) != 1 {
		t.Errorf("requests: %v", bark.Requests())
	}
}

func TestForward(t *testing.T) {
	for _, pfx := range []string{prefix, ""} {
		bark := barktest.NewServer(t, pfx, user, password)
		c := New(bark.URL, time.Second, Options{Prefix: pfx, User: user, Password: password})

		status, ct, body, err := c.Forward(context.Background(), "ping", "")
		if err != nil || status != 200 || ct != "application/json" || !strings.Contains(string(body), barktest.Marker) {
			t.Errorf("prefix %q ping: %d %q %s %v", pfx, status, ct, body, err)
		}

		query := "devicetoken=EXAMPLEDEVICETOKEN1&device_type=watchos&key=EXAMPLEDEVICEKEY1"
		status, _, body, err = c.Forward(context.Background(), "register", query)
		if err != nil || status != 200 || !strings.Contains(string(body), `"key":"EXAMPLEDEVICEKEY1"`) {
			t.Errorf("prefix %q register: %d %s %v", pfx, status, body, err)
		}
		want, _ := url.ParseQuery(query)
		if got := bark.Registrations(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
			t.Errorf("prefix %q registrations: %v", pfx, got)
		}

		// bark-server's errors come back unchanged too.
		status, _, body, err = c.Forward(context.Background(), "register", "")
		if err != nil || status != 400 || !strings.Contains(string(body), "device token is empty "+barktest.Marker) {
			t.Errorf("prefix %q register without token: %d %s %v", pfx, status, body, err)
		}
	}
}

func TestForwardKeepsRawQuery(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.RawQuery
		w.WriteHeader(http.StatusTeapot)
	}))
	defer srv.Close()
	raw := "key=EXAMPLEDEVICEKEY1&devicetoken=a%2Bb+c&device_type=ios"
	status, _, _, err := New(srv.URL, time.Second, Options{Prefix: prefix}).Forward(context.Background(), "register", raw)
	if err != nil || got != raw || status != http.StatusTeapot {
		t.Errorf("query %q, status %d, err %v", got, status, err)
	}
}

func TestForwardFailures(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"timeout": func(w http.ResponseWriter, _ *http.Request) { time.Sleep(200 * time.Millisecond) },
		"too large": func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(strings.Repeat(barktest.Marker, maxResponse/len(barktest.Marker)+1)))
		},
	}
	for name, h := range cases {
		srv := httptest.NewServer(h)
		_, _, _, err := New(srv.URL, 50*time.Millisecond, Options{Prefix: prefix, User: user, Password: password}).Forward(context.Background(), "ping", "key=EXAMPLEDEVICEKEY1")
		srv.Close()
		checkFailure(t, name, err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	_, _, _, err := New(srv.URL, time.Second, Options{Prefix: prefix, User: user, Password: password}).Forward(context.Background(), "register", "key=EXAMPLEDEVICEKEY1")
	checkFailure(t, "connection refused", err)
}
