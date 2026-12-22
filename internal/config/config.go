// Package config reads and validates the YAML configuration (spec §7).
//
// Errors name the item and key, never a value: the file holds secrets, and
// the yaml package's errors can quote values, so they are never passed through.
package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/d0u9/bark-gate/internal/access"
	"github.com/d0u9/bark-gate/internal/push"
	"github.com/d0u9/bark-gate/internal/ratelimit"
	"github.com/d0u9/bark-gate/internal/watchdog"
)

// Config is a validated configuration, made of the domain packages' values.
type Config struct {
	TitlePrefixes map[string]string
	Listen        string
	Upstream      Upstream
	Limits        push.Limits
	Directory     *access.Directory
	Rates         map[string]ratelimit.Rate // by principal; absent means no limit
	Heartbeats    []watchdog.Target
	AppRate       ratelimit.Rate // the App channel's global rate; zero when disabled
	StateFile     string         // the watchdog state file; empty keeps state in memory
	LogLevel      slog.Level     // the lowest level logged; info by default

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
	TitlePrefixes map[string]string `yaml:"audience_title_prefixes"`
	Listen        string
	Upstream      Upstream
	Limits        push.Limits
	Audiences     map[string][]string
	Principals    map[string]principal
	App           *appSection
	Watchdog      struct {
		StateFile string `yaml:"state_file"`
	}
	Log struct{ Level string }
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
		Timeout       time.Duration
		Notify        []string
		Set           map[string]string
		LostTitle     string `yaml:"lost_title"`
		RestoredTitle string `yaml:"restored_title"`
	}
}

var (
	namePattern = regexp.MustCompile(`^[a-z0-9-]+$`)
	keyPattern  = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`) // URL path safe, no escaping

	unknownField = regexp.MustCompile(`^line (\d+): field (\S+) not found`)
	configKey    = regexp.MustCompile(`^[a-z_]{1,32}$`) // what a mistyped config key looks like
	lineNumber   = regexp.MustCompile(`line (\d+)`)
)

// minTokenLen is about 128 bits of random base64url (spec §7). It is a
// security floor, so it is not configurable.
const minTokenLen = 22

// logLevels are the values of log.level; absent means info (spec §7). There is
// no "error": it would hide warnings the operator must see.
var logLevels = map[string]slog.Level{"": slog.LevelInfo, "debug": slog.LevelDebug, "info": slog.LevelInfo,
	"warn": slog.LevelWarn}

// Load reads and validates a configuration. The error lists every problem.
func Load(r io.Reader) (*Config, error) {
	f, err := decode(r)
	if err != nil {
		return nil, err
	}
	l := &loader{f: f, c: &Config{Listen: f.Listen, Upstream: f.Upstream, Limits: f.Limits, Rates: map[string]ratelimit.Rate{},
		StateFile: f.Watchdog.StateFile}}
	l.checkTop()
	l.checkAudienceNames()
	for _, name := range slices.Sorted(maps.Keys(f.TitlePrefixes)) {
		l.checkAudiences("audience_title_prefixes", []string{name})
	}
	l.c.TitlePrefixes = f.TitlePrefixes
	l.placeholder("upstream.prefix", f.Upstream.Prefix)
	l.placeholder("upstream.password", f.Upstream.Password)
	for _, name := range slices.Sorted(maps.Keys(f.Principals)) {
		l.addPrincipal(name)
	}
	l.checkSecretReuse()
	appKey := l.loadApp()
	if len(l.errs) > 0 {
		return nil, errors.Join(l.errs...)
	}
	d, err := access.New(f.Audiences, l.principals, appKey)
	if err != nil {
		return nil, err // names principals or the app key, never a secret
	}
	l.c.Directory = d
	for i, hb := range l.c.Heartbeats {
		l.c.Heartbeats[i].Deliveries = d.Deliveries(hb.Audiences, f.TitlePrefixes)
	}
	return l.c, nil
}

// decode parses the YAML strictly into the file format.
func decode(r io.Reader) (file, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return file{}, errors.New("reading config failed")
	}
	f := file{Limits: push.DefaultLimits}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return file{}, yamlError(err)
	}
	// A later document would be ignored silently, overrides and revocations
	// included.
	if dec.Decode(new(yaml.Node)) != io.EOF {
		return file{}, errors.New("config must be a single YAML document")
	}
	// A bare "app:" decodes to nil, like no app at all; it must not disable
	// the channel silently.
	var top map[string]any
	if err := yaml.Unmarshal(data, &top); err != nil {
		return file{}, yamlError(err)
	}
	if _, present := top["app"]; present && f.App == nil {
		f.App = &appSection{}
	}
	return f, nil
}

// loader validates a decoded file and builds the Config, collecting every
// problem instead of stopping at the first.
type loader struct {
	f          file
	c          *Config
	errs       []error
	principals []access.Principal
}

func (l *loader) fail(item, format string, args ...any) {
	l.errs = append(l.errs, fmt.Errorf("%s: "+format, append([]any{item}, args...)...))
}

func (l *loader) placeholder(item, secret string) {
	if strings.Contains(secret, placeholderMarker) {
		l.c.placeholders = append(l.c.placeholders, item)
	}
}

func (l *loader) checkAudiences(item string, names []string) {
	for _, a := range names {
		if _, ok := l.f.Audiences[a]; !ok {
			l.fail(item, "references an unknown audience") // the name could be a misplaced device key
		}
	}
}

// checkTop checks listen, upstream, limits and log.
func (l *loader) checkTop() {
	f := l.f
	if f.Listen == "" {
		l.fail("listen", "required")
	}
	if u, err := url.Parse(f.Upstream.URL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		// Credentials belong in user and password, where they are kept out of
		// output; a query or fragment would swallow the paths appended to it.
		l.fail("upstream.url", "must be an http or https URL without credentials, query or fragment")
	}
	if p := f.Upstream.Prefix; p != "" && (!keyPattern.MatchString(p) || p == "." || p == "..") {
		l.fail("upstream.prefix", "one path segment of A-Z a-z 0-9 - . _ ~")
	}
	if f.Upstream.Timeout <= 0 {
		l.fail("upstream.timeout", "required and positive")
	}
	if (f.Upstream.User == "") != (f.Upstream.Password == "") {
		l.fail("upstream", "user and password must be set together")
	}
	if min(f.Limits.Title, f.Limits.Subtitle, f.Limits.Body) < 1 {
		l.fail("limits", "values must be positive integers")
	}
	level, ok := logLevels[f.Log.Level]
	if !ok {
		l.fail("log.level", `must be "debug", "info" or "warn"`)
	}
	l.c.LogLevel = level
}

func (l *loader) checkAudienceNames() {
	for _, name := range slices.Sorted(maps.Keys(l.f.Audiences)) {
		item := "audiences." + shown(name)
		if !namePattern.MatchString(name) {
			l.fail(item, "name may contain only a-z, 0-9 and -")
		}
		if keys := l.f.Audiences[name]; len(keys) == 0 || slices.Contains(keys, "") {
			l.fail(item, "must list device keys, none empty")
		}
	}
}

// addPrincipal checks one principal and adds it, with its rate and
// heartbeat, to the result.
func (l *loader) addPrincipal(name string) {
	p, item := l.f.Principals[name], "principals."+shown(name)
	if !namePattern.MatchString(name) {
		l.fail(item, "name may contain only a-z, 0-9 and -")
	}
	if len(p.Token) < minTokenLen {
		l.fail(item+".token", "required, at least %d characters", minTokenLen)
	}
	l.placeholder(item+".token", p.Token)
	via := map[string]access.Via{"header": access.ViaHeader, "url": access.ViaURL}[p.Via]
	if via == 0 {
		l.fail(item+".via", `must be "header" or "url"`)
	}
	l.checkAudiences(item+".audiences", p.Audiences)
	set, err := push.NewSet(p.Set)
	if err != nil {
		l.fail(item+".set", "%v", err)
	}
	if p.Rate != "" {
		if l.c.Rates[name], err = ratelimit.ParseRate(p.Rate); err != nil {
			l.fail(item+".rate", "%v", err)
		}
	}
	if p.Heartbeat != nil {
		l.addHeartbeat(name, item+".heartbeat")
	}
	l.principals = append(l.principals, access.Principal{Name: name, Token: p.Token, Via: via,
		Audiences: p.Audiences, Set: set, Heartbeat: p.Heartbeat != nil})
}

func (l *loader) addHeartbeat(name, item string) {
	hb := l.f.Principals[name].Heartbeat
	if hb.Timeout < time.Minute {
		l.fail(item+".timeout", "must be at least 1m")
	}
	if len(hb.Notify) == 0 {
		l.fail(item+".notify", "required")
	}
	l.checkAudiences(item+".notify", hb.Notify)
	set, err := push.NewSet(hb.Set)
	if err != nil {
		l.fail(item+".set", "%v", err)
	}
	l.c.Heartbeats = append(l.c.Heartbeats, watchdog.Target{Principal: name, Timeout: hb.Timeout,
		Audiences: hb.Notify, Set: set, LostTitle: hb.LostTitle, RestoredTitle: hb.RestoredTitle})
}

// checkSecretReuse rejects a prefix or password that repeats a token or the
// app key, which are handed to senders and phones; reused, they would be
// exposed with them. Tokens and the app key are compared with each other in
// access.
func (l *loader) checkSecretReuse() {
	exposed := map[string]bool{}
	for _, p := range l.f.Principals {
		exposed[p.Token] = true
	}
	if l.f.App != nil {
		exposed[l.f.App.Key] = true
	}
	if pre := l.f.Upstream.Prefix; pre != "" && (exposed[pre] || pre == l.f.Upstream.Password) {
		l.fail("upstream.prefix", "must differ from every token, app.key and upstream.password")
	}
	if pw := l.f.Upstream.Password; pw != "" && exposed[pw] {
		l.fail("upstream.password", "must differ from every token and app.key")
	}
}

// loadApp checks the app section and returns the app key, empty when the
// App channel is disabled.
func (l *loader) loadApp() string {
	if l.f.App == nil {
		return ""
	}
	key := l.f.App.Key
	l.placeholder("app.key", key)
	if len(key) < minTokenLen || !keyPattern.MatchString(key) {
		l.fail("app.key", "required, at least %d characters from A-Z a-z 0-9 - . _ ~", minTokenLen)
	}
	var err error
	if l.c.AppRate, err = ratelimit.ParseRate(cmp.Or(l.f.App.Rate, defaultAppRate)); err != nil {
		l.fail("app.rate", "%v", err)
	}
	return key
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
