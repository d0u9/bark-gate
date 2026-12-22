package upstream

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/barktest"
	"github.com/d0u9/bark-gate/internal/push"
)

// proxyHits counts requests that reached the proxy set in TestMain.
var proxyHits atomic.Int64

// TestMain sets the proxy variables before any test runs, because net/http
// reads them only once per process.
func TestMain(m *testing.M) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxyHits.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	for _, k := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy"} {
		os.Setenv(k, proxy.URL)
	}
	code := m.Run()
	proxy.Close()
	os.Exit(code)
}

func TestProxyIgnored(t *testing.T) {
	bark := barktest.NewServer(t, prefix, "", "")
	// Go never proxies loopback addresses, but 0.0.0.0 is not one; it still
	// reaches the local fake bark-server.
	url := strings.Replace(bark.URL, "127.0.0.1", "0.0.0.0", 1)
	if err := New(url, time.Second, Options{Prefix: prefix}).Send(context.Background(), keys[:1], push.Message{Body: "b"}); err != nil {
		t.Fatal(err)
	}
	if n := len(bark.Requests()); n != 1 || proxyHits.Load() != 0 {
		t.Errorf("bark-server got %d requests, proxy got %d", n, proxyHits.Load())
	}
}
