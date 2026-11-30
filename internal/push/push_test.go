package push

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestBuild(t *testing.T) {
	set, err := NewSet(map[string]string{"level": "timeSensitive", "group": "monitor"})
	if err != nil {
		t.Fatal(err)
	}
	m, dropped, err := Build(map[string]any{
		"title": "t", "subtitle": "s", "body": "b",
		"device_key": "EXAMPLEDEVICEKEY9", "device_keys": []any{"EXAMPLEDEVICEKEY9"},
		"level": "critical", "group": "x", "url": "https://example.com", "call": "1",
		"sound": "x", "icon": "x", "ciphertext": "x",
	}, DefaultLimits, set)
	if err != nil {
		t.Fatal(err)
	}
	want := Message{Title: "t", Subtitle: "s", Body: "b", Set: set}
	if !reflect.DeepEqual(m, want) {
		t.Errorf("got %+v, want %+v", m, want)
	}
	if dropped != 9 {
		t.Errorf("dropped %d, want 9", dropped)
	}
}

func TestBuildInvalid(t *testing.T) {
	lim := Limits{Title: 3, Subtitle: 3, Body: 6}
	for name, in := range map[string]map[string]any{
		"no body":           {"title": "t"},
		"empty body":        {"body": ""},
		"body not string":   {"body": 1.0},
		"title not string":  {"body": "b", "title": nil},
		"title too long":    {"body": "b", "title": "abcd"},
		"subtitle too long": {"body": "b", "subtitle": "abcd"},
		"body too long":     {"body": "中文中"}, // 9 UTF-8 bytes, 3 runes
	} {
		_, _, err := Build(in, lim, nil)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err %v, want ErrInvalid", name, err)
		}
	}
	if _, _, err := Build(map[string]any{"body": "中文"}, lim, nil); err != nil {
		t.Errorf("6 bytes at limit 6: %v", err)
	}
}

func TestBuildErrorHasNoContent(t *testing.T) {
	_, _, err := Build(map[string]any{"body": "SECRETBODY", "title": strings.Repeat("SECRETTITLE", 100)}, DefaultLimits, nil)
	if err == nil || strings.Contains(err.Error(), "SECRET") {
		t.Errorf("err = %v", err)
	}
}

func TestNewSet(t *testing.T) {
	for _, level := range []string{"active", "timeSensitive", "passive", "critical"} {
		if _, err := NewSet(map[string]string{"level": level}); err != nil {
			t.Errorf("level %s: %v", level, err)
		}
	}
	for name, in := range map[string]map[string]string{
		"bad level":   {"level": "SECRETLEVEL"},
		"title":       {"title": "x"},
		"body":        {"body": "x"},
		"device_keys": {"device_keys": "x"},
		"call":        {"call": "1"},
	} {
		_, err := NewSet(in)
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
