// Package access resolves credentials to principals and decides what they
// may do (spec §3, §4). Every refusal is the same opaque denial: callers
// learn only that the request was denied, never why.
package access

import (
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
	"slices"

	"github.com/d0u9/bark-gate/internal/push"
)

// Via is where a credential was presented.
type Via int

const (
	ViaHeader Via = iota + 1 // Authorization: Bearer
	ViaURL                   // query parameter k
)

// Credential is a token and where the request carried it.
type Credential struct {
	Token string
	Via   Via
}

// Principal is one sender and its policy.
type Principal struct {
	Name      string
	Token     string
	Via       Via
	Audiences []string // audiences it may push to
	Set       push.Set
	Heartbeat bool // may call /heartbeat
}

// Grant is what an allowed request may do.
type Grant struct {
	Principal string
	Set       push.Set
	Keys      []string // device keys to push to; empty for heartbeats
}

// Directory holds audiences, principals and the App channel key. It is
// read-only after New.
type Directory struct {
	byDigest  map[[sha256.Size]byte]*Principal
	audiences map[string][]string
	appKey    *[sha256.Size]byte // digest of the App channel key; nil when disabled
}

// New builds a directory. appKey is the App channel key, or empty to disable
// the channel. New rejects duplicate tokens, an appKey equal to a token, and
// references to unknown audiences; errors name principals and audiences,
// never tokens, keys or device keys.
func New(audiences map[string][]string, principals []Principal, appKey string) (*Directory, error) {
	d := &Directory{byDigest: map[[sha256.Size]byte]*Principal{}, audiences: audiences}
	for i := range principals {
		p := &principals[i]
		digest := sha256.Sum256([]byte(p.Token))
		if other, dup := d.byDigest[digest]; dup {
			return nil, fmt.Errorf("principals %s and %s have the same token", other.Name, p.Name)
		}
		for _, a := range p.Audiences {
			if _, ok := audiences[a]; !ok {
				return nil, fmt.Errorf("principal %s: unknown audience %s", p.Name, a)
			}
		}
		d.byDigest[digest] = p
	}
	if appKey != "" {
		digest := sha256.Sum256([]byte(appKey))
		if p, dup := d.byDigest[digest]; dup {
			return nil, fmt.Errorf("app key is the same as the token of principal %s", p.Name)
		}
		d.appKey = &digest
	}
	return d, nil
}

// App reports whether key is the App channel key (spec §16). It compares
// sha256 digests in constant time, and is false when the channel is disabled.
func (d *Directory) App(key string) bool {
	digest := sha256.Sum256([]byte(key))
	return d.appKey != nil && subtle.ConstantTimeCompare(digest[:], d.appKey[:]) == 1
}

// authenticate finds the principal for c. The lookup is by sha256 digest,
// so its timing does not depend on how much of a token matches.
func (d *Directory) authenticate(c Credential) *Principal {
	p := d.byDigest[sha256.Sum256([]byte(c.Token))]
	if p == nil || p.Via != c.Via {
		return nil
	}
	return p
}

// Push authorizes a push to audience. ok is false for every refusal.
func (d *Directory) Push(c Credential, audience string) (g Grant, ok bool) {
	p := d.authenticate(c)
	if p == nil || !slices.Contains(p.Audiences, audience) {
		return Grant{}, false
	}
	return Grant{Principal: p.Name, Set: p.Set, Keys: d.Keys(audience)}, true
}

// Heartbeat authorizes a heartbeat. ok is false for every refusal.
func (d *Directory) Heartbeat(c Credential) (g Grant, ok bool) {
	p := d.authenticate(c)
	if p == nil || !p.Heartbeat {
		return Grant{}, false
	}
	return Grant{Principal: p.Name}, true
}

// Deliveries groups recipients by marker and keeps the first audience for a shared key.
func (d *Directory) Deliveries(audiences []string, prefixes map[string]string) []push.Delivery {
	var deliveries []push.Delivery
	byPrefix := map[string]int{}
	seen := map[string]bool{}
	for _, audience := range audiences {
		prefix := prefixes[audience]
		for _, key := range d.audiences[audience] {
			if seen[key] {
				continue
			}
			seen[key] = true
			index, ok := byPrefix[prefix]
			if !ok {
				index = len(deliveries)
				byPrefix[prefix] = index
				deliveries = append(deliveries, push.Delivery{Prefix: prefix})
			}
			deliveries[index].Keys = append(deliveries[index].Keys, key)
		}
	}
	return deliveries
}

// Keys merges the device keys of audiences, dropping duplicates and keeping
// first-seen order. Unknown audiences contribute nothing.
func (d *Directory) Keys(audiences ...string) []string {
	var keys []string
	seen := map[string]bool{}
	for _, a := range audiences {
		for _, k := range d.audiences[a] {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	return keys
}
