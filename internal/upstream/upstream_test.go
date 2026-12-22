package upstream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/barktest"
	"github.com/d0u9/bark-gate/internal/push"
)

const (
	prefix   = "EXAMPLEPREFIX"
	user     = "EXAMPLEUSER"
	password = "EXAMPLEPASSWORD0000"
)

var keys = []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"}

// leaks are strings no error may contain.
var leaks = []string{prefix, password, "EXAMPLEDEVICEKEY", barktest.Marker, "127.0.0.1"}

func TestSendRequest(t *testing.T) {
	bark := barktest.NewServer(t, prefix, user, password)
	m := push.Message{Title: "t", Subtitle: "s", Body: "b", Set: push.Set{"level": "timeSensitive", "group": "monitor"}}
	if err := New(bark.URL+"/", time.Second, Options{Prefix: prefix, User: user, Password: password}).Send(context.Background(), keys, m); err != nil {
		t.Fatal(err)
	}
	// One key is still an array; empty optional fields and absent basic auth are omitted.
	plain := barktest.NewServer(t, prefix, "", "")
	if err := New(plain.URL, time.Second, Options{Prefix: prefix}).Send(context.Background(), keys[:1], push.Message{Body: "b"}); err != nil {
		t.Fatal(err)
	}
	got := append(bark.Requests(), plain.Requests()...)
	want := []map[string]any{
		{"device_keys": []any{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"},
			"title": "t", "subtitle": "s", "body": "b", "level": "timeSensitive", "group": "monitor"},
		{"device_keys": []any{"EXAMPLEDEVICEKEY1"}, "body": "b"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("bodies %v, want %v", got, want)
	}
}

func TestSendFailures(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"5xx":          func(w http.ResponseWriter, _ *http.Request) { http.Error(w, barktest.Marker, 500) },
		"418 bad auth": func(w http.ResponseWriter, _ *http.Request) { http.Error(w, barktest.Marker, http.StatusTeapot) },
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/"+barktest.Marker, http.StatusTemporaryRedirect)
		},
		"400 envelope": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			fmt.Fprintf(w, `{"code":400,"message":"%s"}`, barktest.Marker)
		},
		"top-level code": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"code":500,"message":"%s","data":[]}`, barktest.Marker)
		},
		"one key failed":  func(w http.ResponseWriter, _ *http.Request) { barktest.Batch(w, 200, 400) },
		"all keys failed": func(w http.ResponseWriter, _ *http.Request) { barktest.Batch(w, 400, 500) },
		"data too short":  func(w http.ResponseWriter, _ *http.Request) { barktest.Batch(w, 200) },
		"data too long":   func(w http.ResponseWriter, _ *http.Request) { barktest.Batch(w, 200, 200, 200) },
		"no data": func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"code":200,"message":"%s"}`, barktest.Marker)
		},
		"not JSON": func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, barktest.Marker) },
		"timeout": func(w http.ResponseWriter, _ *http.Request) {
			time.Sleep(200 * time.Millisecond)
			barktest.Batch(w, 200, 200)
		},
	}
	for name, h := range cases {
		srv := httptest.NewServer(h)
		err := New(srv.URL, 50*time.Millisecond, Options{Prefix: prefix, User: user, Password: password}).Send(context.Background(), keys, push.Message{Body: "b"})
		srv.Close()
		checkFailure(t, name, err)
	}

	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	checkFailure(t, "connection refused", New(srv.URL, time.Second, Options{Prefix: prefix, User: user, Password: password}).Send(context.Background(), keys, push.Message{Body: "b"}))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	checkFailure(t, "canceled", New("http://192.0.2.1", time.Second, Options{Prefix: prefix, User: user, Password: password}).Send(ctx, keys, push.Message{Body: "b"}))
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

// A batch where only some keys fail is a partial failure: bark-server has
// already delivered to the rest. A batch where every key fails is a rejection.
func TestSendPartial(t *testing.T) {
	for name, tc := range map[string]struct {
		codes   []int
		partial bool
	}{
		"one of two rejected": {[]int{200, 400}, true},
		"all rejected":        {[]int{400, 500}, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { barktest.Batch(w, tc.codes...) }))
		err := New(srv.URL, time.Second, Options{Prefix: prefix, User: user, Password: password}).Send(context.Background(), keys, push.Message{Body: "b"})
		srv.Close()
		checkFailure(t, name, err)
		if errors.Is(err, push.ErrPartial) != tc.partial {
			t.Errorf("%s: partial = %v, want %v (%v)", name, !tc.partial, tc.partial, err)
		}
		if errors.Is(err, push.ErrRejected) == tc.partial {
			t.Errorf("%s: rejected = %v, want %v (%v)", name, tc.partial, !tc.partial, err)
		}
	}
}
