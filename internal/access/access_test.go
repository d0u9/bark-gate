package access

import (
	"reflect"
	"strings"
	"testing"

	"github.com/d0u9/bark-gate/internal/push"
)

const (
	appKey   = "EXAMPLEAPPKEY0000000000000000000"
	hdrToken = "EXAMPLETOKENHEADER0000000000000000"
	urlToken = "EXAMPLETOKENURL00000000000000000000"
)

func directory(t *testing.T) *Directory {
	t.Helper()
	d, err := New(map[string][]string{
		"alice": {"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"},
		"bob":   {"EXAMPLEDEVICEKEY3"},
		"home":  {"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2", "EXAMPLEDEVICEKEY3"},
	}, []Principal{
		{Name: "host-a-monitor", Token: hdrToken, Via: ViaHeader, Audiences: []string{"alice"},
			Set: push.Set{"group": "monitor"}, Heartbeat: true},
		{Name: "bob-shortcut", Token: urlToken, Via: ViaURL, Audiences: []string{"bob"}},
	}, appKey)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestPushAllowed(t *testing.T) {
	g, ok := directory(t).Push(Credential{hdrToken, ViaHeader}, "alice")
	want := Grant{Principal: "host-a-monitor", Set: push.Set{"group": "monitor"},
		Keys: []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2"}}
	if !ok || !reflect.DeepEqual(g, want) {
		t.Errorf("got %+v %v", g, ok)
	}
	if _, ok := directory(t).Push(Credential{urlToken, ViaURL}, "bob"); !ok {
		t.Error("url principal denied")
	}
}

func TestDenials(t *testing.T) {
	d := directory(t)
	push := map[string]struct {
		c        Credential
		audience string
	}{
		"header token in url":   {Credential{hdrToken, ViaURL}, "alice"},
		"url token in header":   {Credential{urlToken, ViaHeader}, "bob"},
		"wrong token":           {Credential{"EXAMPLETOKENWRONG00000000000000000", ViaHeader}, "alice"},
		"empty token":           {Credential{"", ViaHeader}, "alice"},
		"token prefix":          {Credential{hdrToken[:20], ViaHeader}, "alice"},
		"audience not granted":  {Credential{hdrToken, ViaHeader}, "bob"},
		"audience not existing": {Credential{hdrToken, ViaHeader}, "nobody"},
		"empty audience":        {Credential{hdrToken, ViaHeader}, ""},
	}
	for name, c := range push {
		if g, ok := d.Push(c.c, c.audience); ok || !reflect.DeepEqual(g, Grant{}) {
			t.Errorf("push %s: got %+v %v", name, g, ok)
		}
	}
	for name, c := range map[string]Credential{
		"no heartbeat policy": {urlToken, ViaURL},
		"wrong via":           {hdrToken, ViaURL},
		"wrong token":         {"EXAMPLETOKENWRONG00000000000000000", ViaHeader},
	} {
		if g, ok := d.Heartbeat(c); ok || !reflect.DeepEqual(g, Grant{}) {
			t.Errorf("heartbeat %s: got %+v %v", name, g, ok)
		}
	}
	if g, ok := d.Heartbeat(Credential{hdrToken, ViaHeader}); !ok || g.Principal != "host-a-monitor" {
		t.Errorf("heartbeat allowed: got %+v %v", g, ok)
	}
}

func TestDeliveriesDeduplicate(t *testing.T) {
	got := directory(t).Deliveries([]string{"alice", "home", "bob", "nobody"}, nil)
	want := []push.Delivery{{Keys: []string{"EXAMPLEDEVICEKEY1", "EXAMPLEDEVICEKEY2", "EXAMPLEDEVICEKEY3"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestNewErrorsHaveNoSecrets(t *testing.T) {
	for name, ps := range map[string][]Principal{
		"duplicate token":  {{Name: "a", Token: hdrToken}, {Name: "b", Token: hdrToken}},
		"unknown audience": {{Name: "a", Token: hdrToken, Audiences: []string{"nobody"}}},
	} {
		_, err := New(map[string][]string{"alice": {"EXAMPLEDEVICEKEY1"}}, ps, "")
		if err == nil || strings.Contains(err.Error(), "EXAMPLE") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestApp(t *testing.T) {
	d := directory(t)
	if !d.App(appKey) {
		t.Error("app key rejected")
	}
	for _, k := range []string{"", appKey[:20], appKey + "0", hdrToken} {
		if d.App(k) {
			t.Errorf("%q accepted", k)
		}
	}
	disabled, err := New(nil, nil, "")
	if err != nil || disabled.App("") || disabled.App(appKey) {
		t.Errorf("disabled channel: %v", err)
	}
	_, err = New(nil, []Principal{{Name: "host-a-monitor", Token: hdrToken}}, hdrToken)
	if err == nil || strings.Contains(err.Error(), "EXAMPLE") {
		t.Errorf("app key equal to a token: %v", err)
	}
}
