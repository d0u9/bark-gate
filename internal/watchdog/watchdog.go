// Package watchdog tracks heartbeats and alerts when a principal goes
// silent or comes back (spec §5).
package watchdog

import (
	"time"

	"github.com/d0u9/bark-gate/internal/push"
)

// Target is one principal the watchdog checks.
type Target struct {
	Principal string
	Timeout   time.Duration
	Keys      []string // notify device keys, merged and deduplicated
	Set       push.Set
}
