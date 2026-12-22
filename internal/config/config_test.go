package config

import (
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/d0u9/bark-gate/internal/access"
	"github.com/d0u9/bark-gate/internal/push"
	"github.com/d0u9/bark-gate/internal/ratelimit"
	"github.com/d0u9/bark-gate/internal/watchdog"
)

// Secrets used in fixtures; no error may contain any of them.
var secrets = []string{"EXAMPLETOKEN", "EXAMPLEDEVICEKEY", "EXAMPLEPREFIX", "EXAMPLEPASSWORD", "EXAMPLEAPPKEY", "SECRET"}

const valid = `
listen: 127.0.0.1:8090
upstream:
  url: http://127.0.0.1:8081
  prefix: EXAMPLEPREFIX
  timeout: 10s
  user: EXAMPLEUSER
  password: EXAMPLEPASSWORD0000
limits: {body: 1000}
app:
  key: EXAMPLEAPPKEY0000000000000000000
audiences:
  alice: [EXAMPLEDEVICEKEY1, EXAMPLEDEVICEKEY2]
  home: [EXAMPLEDEVICEKEY2, EXAMPLEDEVICEKEY3]
principals:
  host-a-monitor:
    token: EXAMPLETOKENHEADER0000000000000000
    via: header
    audiences: [alice]
    set: {level: critical}
    rate: 30/min
    heartbeat:
      timeout: 45m
      notify: [alice, home]
      set: {group: monitor}
  bob-shortcut:
    token: EXAMPLETOKENURL00000000000000000000
    via: url
`

func TestLoadValid(t *testing.T) {
	c, err := Load(strings.NewReader(valid))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:8090" || c.Upstream != (Upstream{"http://127.0.0.1:8081", "EXAMPLEPREFIX", "EXAMPLEUSER", "EXAMPLEPASSWORD0000", 10 * time.Second}) {
		t.Errorf("listen/upstream: %+v %+v", c.Listen, c.Upstream)
	}
	if c.Limits != (push.Limits{Title: 256, Subtitle: 256, Body: 1000}) {
		t.Errorf("limits: %+v", c.Limits)
	}
	if !reflect.DeepEqual(c.Rates, map[string]ratelimit.Rate{"host-a-monitor": {N: 30, Per: time.Minute}}) {
		t.Errorf("rates: %+v", c.Rates)
	}
	want := []watchdog.Target{{Principal: "host-a-monitor", Timeout: 45 * time.Minute, Audiences: []string{"alice", "home"},
		Deliveries: []push.Delivery{{Keys: []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2", "EXAMPLEDEVICEKEY3"}}}, Set: push.Set{"group": "monitor"}}}
	if !reflect.DeepEqual(c.Heartbeats, want) {
		t.Errorf("heartbeats: %+v", c.Heartbeats)
	}
	g, ok := c.Directory.Push(access.Credential{Token: "EXAMPLETOKENHEADER0000000000000000", Via: access.ViaHeader}, "alice")
	if !ok || !reflect.DeepEqual(g.Set, push.Set{"level": "critical"}) {
		t.Errorf("directory push: %+v %v", g, ok)
	}
	if _, ok := c.Directory.Heartbeat(access.Credential{Token: "EXAMPLETOKENURL00000000000000000000", Via: access.ViaURL}); ok {
		t.Error("principal without heartbeat may heartbeat")
	}
}

func TestLoadExample(t *testing.T) {
	f, err := os.Open("../../examples/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c, err := Load(f)
	if err != nil {
		t.Fatal(err)
	}
	// Every secret in the example is a placeholder, so it can never be run as is.
	want := []string{"upstream.prefix", "principals.bob-shortcut.token",
		"principals.host-a-monitor.token", "app.key"}
	if !reflect.DeepEqual(c.Placeholders(), want) {
		t.Errorf("placeholders %v, want %v", c.Placeholders(), want)
	}
	if len(c.Heartbeats) != 1 {
		t.Fatalf("heartbeat count: %d", len(c.Heartbeats))
	}
	hb := c.Heartbeats[0]
	if hb.LostTitle != "Host A offline" || hb.RestoredTitle != "Host A online" {
		t.Errorf("alert titles: %q, %q", hb.LostTitle, hb.RestoredTitle)
	}
	if want := []push.Delivery{{Keys: []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"}, Prefix: "🔧"}}; !reflect.DeepEqual(hb.Deliveries, want) {
		t.Error("example watchdog deliveries do not match the configured audience prefix")
	}
}

func TestLoadHeartbeatTitlesIndependently(t *testing.T) {
	for _, tc := range []struct {
		name, config, lost, restored string
	}{
		{"lost only", "lost_title: Offline", "Offline", ""},
		{"restored only", "restored_title: Online", "", "Online"},
		{"explicit empty", `lost_title: ""` + "\n      " + `restored_title: ""`, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := Load(strings.NewReader(strings.Replace(valid, "timeout: 45m", "timeout: 45m\n      "+tc.config, 1)))
			if err != nil {
				t.Fatal(err)
			}
			hb := c.Heartbeats[0]
			if hb.LostTitle != tc.lost || hb.RestoredTitle != tc.restored {
				t.Errorf("alert titles: %q, %q", hb.LostTitle, hb.RestoredTitle)
			}
		})
	}
}

// Each case edits the valid config so that one rule fails.
func TestLoadRejects(t *testing.T) {
	cases := map[string]struct{ old, new, want string }{
		"listen missing":        {"listen: 127.0.0.1:8090", "", "listen:"},
		"url not http":          {"url: http://127.0.0.1:8081", "url: ftp://127.0.0.1", "upstream.url:"},
		"url with credentials":  {"url: http://127.0.0.1:8081", "url: http://u:SECRETx@127.0.0.1:8081", "upstream.url:"},
		"url with query":        {"url: http://127.0.0.1:8081", "url: http://127.0.0.1:8081/?a=b", "upstream.url:"},
		"url with empty query":  {"url: http://127.0.0.1:8081", "url: http://127.0.0.1:8081/?", "upstream.url:"},
		"url with fragment":     {"url: http://127.0.0.1:8081", "url: http://127.0.0.1:8081/#x", "upstream.url:"},
		"prefix with query":     {"prefix: EXAMPLEPREFIX", "prefix: EXAMPLEPREFIX?x", "upstream.prefix:"},
		"prefix dot dot":        {"prefix: EXAMPLEPREFIX", "prefix: ..", "upstream.prefix:"},
		"prefix with space":     {"prefix: EXAMPLEPREFIX", `prefix: "EXAMPLE PREFIX"`, "upstream.prefix:"},
		"prefix with slash":     {"prefix: EXAMPLEPREFIX", "prefix: /EXAMPLEPREFIX", "upstream.prefix:"},
		"app key short":         {"key: EXAMPLEAPPKEY0000000000000000000", "key: EXAMPLEAPPKEY0", "app.key:"},
		"app key missing":       {"key: EXAMPLEAPPKEY0000000000000000000", "rate: 1/s", "app.key:"},
		"app key equals token":  {"key: EXAMPLEAPPKEY0000000000000000000", "key: EXAMPLETOKENURL00000000000000000000", "same as the token"},
		"app rate bad":          {"key: EXAMPLEAPPKEY0000000000000000000", "key: EXAMPLEAPPKEY0000000000000000000\n  rate: 30/day", "app.rate:"},
		"app key with slash":    {"key: EXAMPLEAPPKEY0000000000000000000", "key: EXAMPLEAPPKEY00000000000000/0000", "app.key:"},
		"app key with space":    {"key: EXAMPLEAPPKEY0000000000000000000", `key: "EXAMPLEAPPKEY000000000000000 0000"`, "app.key:"},
		"app empty":             {"app:\n  key: EXAMPLEAPPKEY0000000000000000000\n", "app:\n", "app.key:"},
		"app unknown key":       {"key: EXAMPLEAPPKEY0000000000000000000", "key: EXAMPLEAPPKEY0000000000000000000\n  kye: x", `unknown key "kye"`},
		"timeout missing":       {"timeout: 10s\n  user", "user", "upstream.timeout:"},
		"timeout bad":           {"timeout: 10s", "timeout: SECRETx", "invalid value"},
		"user without password": {"password: EXAMPLEPASSWORD0000", "", "upstream:"},
		"empty password":        {"password: EXAMPLEPASSWORD0000", `password: ""`, "upstream:"},
		"log level":             {"limits:", "log: {level: SECRET}\nlimits:", "log.level:"},
		"log level error":       {"limits:", "log: {level: error}\nlimits:", "log.level:"},
		"limit zero":            {"body: 1000", "body: 0", "limits:"},
		"limit not int":         {"body: 1000", "body: SECRETx", "invalid value"},
		"audience name":         {"alice: [", "Alice: [", "audiences.<invalid name>:"},
		"audience empty":        {"home: [EXAMPLEDEVICEKEY2, EXAMPLEDEVICEKEY3]", "home: []", "audiences.home:"},
		"audience empty key":    {"home: [EXAMPLEDEVICEKEY2, EXAMPLEDEVICEKEY3]", `home: [""]`, "audiences.home:"},
		"principal name":        {"bob-shortcut:", "bob_shortcut:", "principals.<invalid name>:"},
		"token missing":         {"token: EXAMPLETOKENURL00000000000000000000", "", "bob-shortcut.token:"},
		"token short":           {"EXAMPLETOKENURL00000000000000000000", "EXAMPLETOKENURL000000", "bob-shortcut.token:"},
		"token duplicate":       {"EXAMPLETOKENURL00000000000000000000", "EXAMPLETOKENHEADER0000000000000000", "same token"},
		"via bad":               {"via: url", "via: query", "bob-shortcut.via:"},
		"audience unknown":      {"audiences: [alice]", "audiences: [EXAMPLEDEVICEKEY1]", "host-a-monitor.audiences:"},
		"set key":               {"set: {level: critical}", "set: {title: SECRETx}", "host-a-monitor.set:"},
		"set level":             {"set: {level: critical}", "set: {level: SECRETx}", "host-a-monitor.set:"},
		"heartbeat set key":     {"set: {group: monitor}", "set: {device_keys: SECRETx}", "heartbeat.set:"},
		"rate bad":              {"rate: 30/min", "rate: 30/day", "host-a-monitor.rate:"},
		"heartbeat timeout":     {"timeout: 45m", "timeout: 59s", "heartbeat.timeout:"},
		"notify missing":        {"notify: [alice, home]", "", "heartbeat.notify:"},
		"notify unknown":        {"notify: [alice, home]", "notify: [alice, EXAMPLEDEVICEKEY9]", "heartbeat.notify:"},
		"unknown key":           {"via: url", "via: url\n    tokn: SECRETx", `unknown key "tokn"`},
		"secret as key":         {"via: url", "via: url\n    EXAMPLETOKENURL00000000000000000099: x", "unknown key"},
		"secret as audience":    {"home: [", "EXAMPLEDEVICEKEY9: [", "audiences.<invalid name>:"},
		"secret as principal":   {"bob-shortcut:", "EXAMPLETOKENURL00000000000000000077:", "principals.<invalid name>:"},
		"secret as set key":     {"set: {group: monitor}", "set: {EXAMPLETOKENURL00000000000000000055: x}", "heartbeat.set:"},
		"syntax":                {"via: url", "via: [SECRETx", "invalid YAML"},
		"list as key, merge":    {valid, "? [SECRETx]\n: 1\n<<: {listen: a}\n", "invalid YAML"},
		"empty":                 {valid, "", "config is empty"},
		"second document":       {"    via: url\n", "    via: url\n---\nlisten: SECRETx\n", "single YAML document"},
		"prefix is a token":     {"prefix: EXAMPLEPREFIX", "prefix: EXAMPLETOKENURL00000000000000000000", "upstream.prefix:"},
		"prefix is app key":     {"prefix: EXAMPLEPREFIX", "prefix: EXAMPLEAPPKEY0000000000000000000", "upstream.prefix:"},
		"prefix is password":    {"prefix: EXAMPLEPREFIX", "prefix: EXAMPLEPASSWORD0000", "upstream.prefix:"},
		"password is a token":   {"password: EXAMPLEPASSWORD0000", "password: EXAMPLETOKENHEADER0000000000000000", "upstream.password:"},
		"password is app key":   {"password: EXAMPLEPASSWORD0000", "password: EXAMPLEAPPKEY0000000000000000000", "upstream.password:"},
	}
	for name, tc := range cases {
		if !strings.Contains(valid, tc.old) {
			t.Fatalf("%s: fixture lacks %q", name, tc.old)
		}
		_, err := Load(strings.NewReader(strings.Replace(valid, tc.old, tc.new, 1)))
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %q lacks %q", name, err, tc.want)
		}
		for _, s := range secrets {
			if strings.Contains(err.Error(), s) {
				t.Errorf("%s: error contains %s: %q", name, s, err)
			}
		}
	}
}

func TestLoadApp(t *testing.T) {
	c, err := Load(strings.NewReader(valid))
	if err != nil {
		t.Fatal(err)
	}
	if c.AppRate != (ratelimit.Rate{N: 30, Per: time.Minute}) || !c.Directory.App("EXAMPLEAPPKEY0000000000000000000") {
		t.Errorf("app: rate %+v", c.AppRate)
	}
	c, err = Load(strings.NewReader(strings.Replace(valid, "key: EXAMPLEAPPKEY0000000000000000000", "key: EXAMPLEAPPKEY0000000000000000000\n  rate: 5/s", 1)))
	if err != nil || c.AppRate != (ratelimit.Rate{N: 5, Per: time.Second}) {
		t.Errorf("app rate: %+v %v", c, err)
	}
	c, err = Load(strings.NewReader(strings.Replace(valid, "app:\n  key: EXAMPLEAPPKEY0000000000000000000\n", "", 1)))
	if err != nil || c.AppRate != (ratelimit.Rate{}) || c.Directory.App("") {
		t.Errorf("app disabled: %+v %v", c, err)
	}
}

func TestLoadWithoutPrefix(t *testing.T) {
	c, err := Load(strings.NewReader(strings.Replace(valid, "  prefix: EXAMPLEPREFIX\n", "", 1)))
	if err != nil || c.Upstream.Prefix != "" {
		t.Errorf("%+v %v", c, err)
	}
}

// TestLoadErrorOrder locks the order of reported problems: every rule that
// fails is listed, in a fixed order.
func TestLoadErrorOrder(t *testing.T) {
	bad := `
upstream:
  url: ftp://192.0.2.1
  prefix: ".."
  user: EXAMPLEUSER
limits: {body: 0}
app:
  rate: 30/day
audiences:
  Alice: [EXAMPLEDEVICEKEY1]
  home: []
principals:
  a_b:
    via: query
    audiences: [nobody]
    set: {title: x}
    rate: 1/day
    heartbeat:
      timeout: 1s
      set: {title: x}
`
	_, err := Load(strings.NewReader(bad))
	if err == nil {
		t.Fatal("accepted")
	}
	want := `listen: required
upstream.url: must be an http or https URL without credentials, query or fragment
upstream.prefix: one path segment of A-Z a-z 0-9 - . _ ~
upstream.timeout: required and positive
upstream: user and password must be set together
limits: values must be positive integers
audiences.<invalid name>: name may contain only a-z, 0-9 and -
audiences.home: must list device keys, none empty
principals.<invalid name>: name may contain only a-z, 0-9 and -
principals.<invalid name>.token: required, at least 22 characters
principals.<invalid name>.via: must be "header" or "url"
principals.<invalid name>.audiences: references an unknown audience
principals.<invalid name>.set: only level, group, sound, icon and url may be set
principals.<invalid name>.rate: rate must look like "30/min" or "5/s"
principals.<invalid name>.heartbeat.timeout: must be at least 1m
principals.<invalid name>.heartbeat.notify: required
principals.<invalid name>.heartbeat.set: only level, group, sound, icon and url may be set
app.key: required, at least 22 characters from A-Z a-z 0-9 - . _ ~
app.rate: rate must look like "30/min" or "5/s"`
	if got := err.Error(); got != want {
		t.Errorf("error:\n%s\nwant:\n%s", got, want)
	}
}

func TestLoadStateFile(t *testing.T) {
	c, err := Load(strings.NewReader(valid))
	if err != nil || c.StateFile != "" {
		t.Fatalf("default: %q %v", c.StateFile, err)
	}
	c, err = Load(strings.NewReader(valid + "watchdog:\n  state_file: /data/bark-gate/watchdog.json\n"))
	if err != nil || c.StateFile != "/data/bark-gate/watchdog.json" {
		t.Errorf("set: %q %v", c.StateFile, err)
	}
}

func TestLoadLogLevel(t *testing.T) {
	for text, want := range map[string]slog.Level{"": slog.LevelInfo, "log:\n  level: warn\n": slog.LevelWarn} {
		if c, err := Load(strings.NewReader(valid + text)); err != nil || c.LogLevel != want {
			t.Errorf("%q: %v, want level %v", text, err, want)
		}
	}
}

// Whatever the file holds, loading must not panic and no error may contain a
// secret.
func FuzzLoad(f *testing.F) {
	f.Add(valid)
	f.Add("? [SECRETx]\n: 1\n<<: {listen: a}\n")
	f.Add("SECRETx: &a [*a]\nlisten: !!binary SECRETx\n")
	f.Fuzz(func(t *testing.T, input string) {
		_, err := Load(strings.NewReader(input))
		if err == nil {
			return
		}
		for _, s := range secrets {
			if strings.Contains(err.Error(), s) {
				t.Errorf("error contains %s: %q", s, err)
			}
		}
	})
}
