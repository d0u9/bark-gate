// Package config reads and validates the YAML configuration (spec §7).
//
// Errors name the item and key, never a value: the file holds secrets, and
// yaml.v3's own errors can quote values, so they are never passed through.
package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/d0u9/bark-gate/internal/access"
	"github.com/d0u9/bark-gate/internal/push"
	"github.com/d0u9/bark-gate/internal/ratelimit"
	"github.com/d0u9/bark-gate/internal/watchdog"
)

// Config is a validated configuration, made of the domain packages' values.
type Config struct {
	Listen     string
	Upstream   Upstream
	Limits     push.Limits
	Directory  *access.Directory
	Rates      map[string]ratelimit.Rate // by principal; absent means no limit
	Heartbeats []watchdog.Target
	AppRate    ratelimit.Rate // the App channel's global rate; zero when disabled

	placeholders []string // items still holding a documentation placeholder
}

// placeholderMarker is in every placeholder secret in this repository's docs
// and examples. Those values are public, so a config using them is open to
// anyone; real random secrets never contain it.
const placeholderMarker = "EXAMPLE"

// Placeholders lists the items whose secret still contains the placeholder
// marker: tokens, app.key, upstream.password and upstream.prefix. bark-gate
// refuses to run with any of them (spec §7).
func (c *Config) Placeholders() []string { return c.placeholders }

// Upstream is how to reach bark-server.
type Upstream struct {
	URL, Prefix    string // Prefix is empty when bark-server has no url_prefix
	User, Password string // both empty when bark-server has no basic auth
	Timeout        time.Duration
}

// File format. These mirror the YAML, not domain types.
type file struct {
	Listen     string
	Upstream   Upstream
	Limits     push.Limits
	Audiences  map[string][]string
	Principals map[string]principal
	App        *appSection
}

type appSection struct {
	Key  string
	Rate string
}

// defaultAppRate applies when app.rate is not set (spec §7).
const defaultAppRate = "30/min"

type principal struct {
	Token     string
	Via       string
	Audiences []string
	Set       map[string]string
	Rate      string
	Heartbeat *struct {
		Timeout time.Duration
		Notify  []string
		Set     map[string]string
	}
}

var (
	namePattern = regexp.MustCompile(`^[a-z0-9-]+$`)
	keyPattern  = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`) // URL path safe, no escaping

	unknownField = regexp.MustCompile(`^line (\d+): field (\S+) not found`)
	configKey    = regexp.MustCompile(`^[a-z_]{1,32}$`) // what a mistyped config key looks like
	lineNumber   = regexp.MustCompile(`line (\d+)`)
)

const minTokenLen = 22

// Load reads and validates a configuration. The error lists every problem.
func Load(r io.Reader) (*Config, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, errors.New("reading config failed")
	}
	f := file{Limits: push.DefaultLimits}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, yamlError(err)
	}
	// A later document would be ignored silently, overrides and revocations
	// included.
	if dec.Decode(new(yaml.Node)) != io.EOF {
		return nil, errors.New("config must be a single YAML document")
	}
	// A bare "app:" decodes to nil, like no app at all; it must not disable
	// the channel silently.
	var top map[string]any
	yaml.Unmarshal(data, &top)
	if _, present := top["app"]; present && f.App == nil {
		f.App = &appSection{}
	}

	var errs []error
	fail := func(item, format string, args ...any) {
		errs = append(errs, fmt.Errorf("%s: "+format, append([]any{item}, args...)...))
	}

	if f.Listen == "" {
		fail("listen", "required")
	}
	if u, err := url.Parse(f.Upstream.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		// Credentials belong in user and password, where they are kept out of
		// output; a query or fragment would swallow the paths appended to it.
		fail("upstream.url", "must be an http or https URL without credentials, query or fragment")
	}
	if p := f.Upstream.Prefix; p != "" && (!keyPattern.MatchString(p) || p == "." || p == "..") {
		fail("upstream.prefix", "one path segment of A-Z a-z 0-9 - . _ ~")
	}
	if f.Upstream.Timeout <= 0 {
		fail("upstream.timeout", "required and positive")
	}
	if (f.Upstream.User == "") != (f.Upstream.Password == "") {
		fail("upstream", "user and password must be set together")
	}
	if min(f.Limits.Title, f.Limits.Subtitle, f.Limits.Body) < 1 {
		fail("limits", "values must be positive integers")
	}

	for _, name := range slices.Sorted(maps.Keys(f.Audiences)) {
		item := "audiences." + shown(name)
		if !namePattern.MatchString(name) {
			fail(item, "name may contain only a-z, 0-9 and -")
		}
		if len(f.Audiences[name]) == 0 || slices.Contains(f.Audiences[name], "") {
			fail(item, "must list device keys, none empty")
		}
	}
	checkAudiences := func(item string, names []string) {
		for _, a := range names {
			if _, ok := f.Audiences[a]; !ok {
				fail(item, "references an unknown audience") // the name could be a misplaced device key
			}
		}
	}

	c := &Config{Listen: f.Listen, Upstream: f.Upstream, Limits: f.Limits, Rates: map[string]ratelimit.Rate{}}
	placeholder := func(item, secret string) {
		if strings.Contains(secret, placeholderMarker) {
			c.placeholders = append(c.placeholders, item)
		}
	}
	placeholder("upstream.prefix", f.Upstream.Prefix)
	placeholder("upstream.password", f.Upstream.Password)
	var principals []access.Principal
	var notify [][]string // per entry of c.Heartbeats
	for _, name := range slices.Sorted(maps.Keys(f.Principals)) {
		p, item := f.Principals[name], "principals."+shown(name)
		if !namePattern.MatchString(name) {
			fail(item, "name may contain only a-z, 0-9 and -")
		}
		if len(p.Token) < minTokenLen {
			fail(item+".token", "required, at least %d characters", minTokenLen)
		}
		placeholder(item+".token", p.Token)
		via := map[string]access.Via{"header": access.ViaHeader, "url": access.ViaURL}[p.Via]
		if via == 0 {
			fail(item+".via", `must be "header" or "url"`)
		}
		checkAudiences(item+".audiences", p.Audiences)
		set, err := push.NewSet(p.Set)
		if err != nil {
			fail(item+".set", "%v", err)
		}
		if p.Rate != "" {
			if c.Rates[name], err = ratelimit.ParseRate(p.Rate); err != nil {
				fail(item+".rate", "%v", err)
			}
		}
		if hb := p.Heartbeat; hb != nil {
			if hb.Timeout < time.Minute {
				fail(item+".heartbeat.timeout", "must be at least 1m")
			}
			if len(hb.Notify) == 0 {
				fail(item+".heartbeat.notify", "required")
			}
			checkAudiences(item+".heartbeat.notify", hb.Notify)
			hbSet, err := push.NewSet(hb.Set)
			if err != nil {
				fail(item+".heartbeat.set", "%v", err)
			}
			c.Heartbeats = append(c.Heartbeats, watchdog.Target{Principal: name, Timeout: hb.Timeout, Set: hbSet})
			notify = append(notify, hb.Notify)
		}
		principals = append(principals, access.Principal{Name: name, Token: p.Token, Via: via,
			Audiences: p.Audiences, Set: set, Heartbeat: p.Heartbeat != nil})
	}
	// The prefix and password must not repeat a token or the app key, which
	// are handed to senders and phones; reused, they would be exposed with
	// them. Tokens and the app key are compared with each other in access.
	exposed := map[string]bool{}
	for _, p := range f.Principals {
		exposed[p.Token] = true
	}
	if f.App != nil {
		exposed[f.App.Key] = true
	}
	if pre := f.Upstream.Prefix; pre != "" && (exposed[pre] || pre == f.Upstream.Password) {
		fail("upstream.prefix", "must differ from every token, app.key and upstream.password")
	}
	if pw := f.Upstream.Password; pw != "" && exposed[pw] {
		fail("upstream.password", "must differ from every token and app.key")
	}

	appKey := ""
	if f.App != nil {
		appKey = f.App.Key
		placeholder("app.key", appKey)
		if len(appKey) < minTokenLen || !keyPattern.MatchString(appKey) {
			fail("app.key", "required, at least %d characters from A-Z a-z 0-9 - . _ ~", minTokenLen)
		}
		var err error
		if c.AppRate, err = ratelimit.ParseRate(cmp.Or(f.App.Rate, defaultAppRate)); err != nil {
			fail("app.rate", "%v", err)
		}
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}

	d, err := access.New(f.Audiences, principals, appKey)
	if err != nil {
		return nil, err // names principals or the app key, never a secret
	}
	c.Directory = d
	for i := range c.Heartbeats {
		c.Heartbeats[i].Keys = d.Keys(notify[i]...)
	}
	return c, nil
}

// yamlError rebuilds a decoding error from its line number and, for unknown
// keys, the key name. Values are never copied.
func yamlError(err error) error {
	if errors.Is(err, io.EOF) {
		return errors.New("config is empty")
	}
	var te *yaml.TypeError
	if errors.As(err, &te) {
		var errs []error
		for _, e := range te.Errors {
			if m := unknownField.FindStringSubmatch(e); m != nil && configKey.MatchString(m[2]) {
				errs = append(errs, fmt.Errorf("line %s: unknown key %q", m[1], m[2]))
			} else if m != nil {
				errs = append(errs, fmt.Errorf("line %s: unknown key", m[1])) // may be a misplaced secret
			} else if m := lineNumber.FindStringSubmatch(e); m != nil {
				errs = append(errs, fmt.Errorf("line %s: invalid value", m[1]))
			} else {
				errs = append(errs, errors.New("invalid value"))
			}
		}
		return errors.Join(errs...)
	}
	if m := lineNumber.FindStringSubmatch(err.Error()); m != nil {
		return fmt.Errorf("line %s: invalid YAML", m[1])
	}
	return errors.New("invalid YAML")
}

// shown returns name for error messages if it is a valid name. An invalid
// name may be a misplaced secret, such as a device key pasted as an audience
// name, so it is never printed.
func shown(name string) string {
	if namePattern.MatchString(name) {
		return name
	}
	return "<invalid name>"
}
