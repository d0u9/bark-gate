package upstream

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/push"
)

const (
	prefix   = "EXAMPLEPREFIX"
	user     = "EXAMPLEUSER"
	password = "EXAMPLEPASSWORD0000"
	marker   = "UPSTREAMMARKER" // in every fake response; must never surface
)

var keys = []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"}

// leaks are strings no error may contain.
var leaks = []string{prefix, password, "EXAMPLEDEVICEKEY", marker, "127.0.0.1"}

// batch writes bark-server's verified batch response (spec §6) with the
// given per-key codes.
func batch(w http.ResponseWriter, codes ...int) {
	var data []string
	for i, c := range codes {
		data = append(data, fmt.Sprintf(`{"code":%d,"device_key":"EXAMPLEDEVICEKEY%d","message":"%s"}`, c, i+1, marker))
	}
	fmt.Fprintf(w, `{"code":200,"message":"success %s","timestamp":1700000000,"data":[%s]}`, marker, strings.Join(data, ","))
}

func TestSendRequest(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if r.Method != http.MethodPost || r.URL.Path != "/"+prefix+"/push" || r.URL.RawQuery != "" ||
			r.Header.Get("Content-Type") != "application/json" || !ok || u != user || p != password {
			t.Errorf("request: %s %s auth=%v", r.Method, r.URL, ok)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		batch(w, 200, 200)
	}))
	defer srv.Close()

	c := New(srv.URL+"/", prefix, user, password, time.Second)
	m := push.Message{Title: "t", Subtitle: "s", Body: "b", Set: push.Set{"level": "timeSensitive", "group": "monitor"}}
	if err := c.Send(context.Background(), keys, m); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"device_keys": []any{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"},
		"title": "t", "subtitle": "s", "body": "b", "level": "timeSensitive", "group": "monitor"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("body %v, want %v", got, want)
	}

	// One key is still an array; empty optional fields and no basic auth are omitted.
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); ok {
			t.Error("basic auth sent without credentials")
		}
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		batch(w, 200)
	})
	if err := New(srv.URL, prefix, "", "", time.Second).Send(context.Background(), keys[:1], push.Message{Body: "b"}); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"device_keys": []any{"EXAMPLEDEVICEKEY1"}, "body": "b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("body %v, want %v", got, want)
	}
}

func TestSendFailures(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"5xx":          func(w http.ResponseWriter, _ *http.Request) { http.Error(w, marker, 500) },
		"418 bad auth": func(w http.ResponseWriter, _ *http.Request) { http.Error(w, marker, 418) },
		"redirect":     func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/"+marker, 307) },
		"400 envelope": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"code":400,"message":"%s"}`, marker)
		},
		"top-level code": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"code":500,"message":"%s","data":[]}`, marker)
		},
		"one key failed":  func(w http.ResponseWriter, _ *http.Request) { batch(w, 200, 400) },
		"all keys failed": func(w http.ResponseWriter, _ *http.Request) { batch(w, 400, 500) },
		"data too short":  func(w http.ResponseWriter, _ *http.Request) { batch(w, 200) },
		"data too long":   func(w http.ResponseWriter, _ *http.Request) { batch(w, 200, 200, 200) },
		"no data":         func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintf(w, `{"code":200,"message":"%s"}`, marker) },
		"not JSON":        func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, marker) },
		"timeout":         func(w http.ResponseWriter, _ *http.Request) { time.Sleep(200 * time.Millisecond); batch(w, 200, 200) },
	}
	for name, h := range cases {
		srv := httptest.NewServer(h)
		err := New(srv.URL, prefix, user, password, 50*time.Millisecond).Send(context.Background(), keys, push.Message{Body: "b"})
		srv.Close()
		checkFailure(t, name, err)
	}

	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	checkFailure(t, "connection refused", New(srv.URL, prefix, user, password, time.Second).Send(context.Background(), keys, push.Message{Body: "b"}))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	checkFailure(t, "canceled", New("http://192.0.2.1", prefix, user, password, time.Second).Send(ctx, keys, push.Message{Body: "b"}))
}

func checkFailure(t *testing.T, name string, err error) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: succeeded", name)
		return
	}
	for _, s := range leaks {
		if strings.Contains(err.Error(), s) {
			t.Errorf("%s: error contains %s: %q", name, s, err)
		}
	}
	if name == "timeout" && err.Error() != "upstream: timeout" {
		t.Errorf("timeout reported as %q", err)
	}
}
