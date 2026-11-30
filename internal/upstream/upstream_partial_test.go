package upstream

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/push"
)

// A batch where only some keys fail is a partial failure: bark-server has
// already delivered to the rest. A batch where every key fails is not.
func TestSendPartial(t *testing.T) {
	for name, tc := range map[string]struct {
		codes   []int
		partial bool
	}{
		"one of two rejected": {[]int{200, 400}, true},
		"all rejected":        {[]int{400, 500}, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { batch(w, tc.codes...) }))
		err := New(srv.URL, prefix, user, password, time.Second).Send(context.Background(), keys, push.Message{Body: "b"})
		srv.Close()
		checkFailure(t, name, err)
		if errors.Is(err, push.ErrPartial) != tc.partial {
			t.Errorf("%s: partial = %v, want %v (%v)", name, !tc.partial, tc.partial, err)
		}
	}
}
