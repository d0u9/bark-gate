// Package push defines a push message, the Sender that delivers it, and the
// rules that build a message from sender input (spec §4).
package push

import (
	"context"
	"errors"
	"fmt"
)

// Sender delivers one message to a set of device keys.
type Sender interface {
	// Send returns nil only if every key accepted the message. An error
	// wrapping ErrPartial means some keys did and some did not.
	Send(ctx context.Context, deviceKeys []string, m Message) error
}

// Delivery identifies a set of recipients that share a title marker.
type Delivery struct {
	Keys   []string
	Prefix string
}

// SendDeliveries reports partial delivery if any recipient accepted an alert.
func SendDeliveries(ctx context.Context, sender Sender, deliveries []Delivery, m Message) error {
	var failures error
	delivered := false
	for _, delivery := range deliveries {
		err := sender.Send(ctx, delivery.Keys, m.WithTitlePrefix(delivery.Prefix))
		delivered = delivered || err == nil || errors.Is(err, ErrPartial)
		failures = errors.Join(failures, err)
	}
	if failures != nil && delivered {
		return errors.Join(ErrPartial, failures)
	}
	return failures
}

// ErrPartial marks a send that reached some device keys but not all.
var ErrPartial = errors.New("some device keys rejected the push")

// Message is what bark-gate sends upstream: the sender's content fields plus
// the policy's forced fields.
type Message struct {
	Title, Subtitle, Body string
	Set                   Set
}

// WithTitlePrefix applies a configured marker without changing sender content.
func (m Message) WithTitlePrefix(prefix string) Message {
	if prefix != "" {
		if m.Title == "" {
			m.Title = prefix
		} else {
			m.Title = prefix + " " + m.Title
		}
	}
	return m
}

// Limits are the maximum field sizes in UTF-8 bytes.
type Limits struct {
	Title, Subtitle, Body int
}

// DefaultLimits are used when the configuration sets none (spec §7).
var DefaultLimits = Limits{Title: 256, Subtitle: 256, Body: 3072}

// Set holds forced Bark fields from a policy. Build one with NewSet.
type Set map[string]string

var setKeys = map[string]bool{"level": true, "group": true, "sound": true, "icon": true, "url": true}

var levels = map[string]bool{"active": true, "timeSensitive": true, "passive": true, "critical": true}

// NewSet validates forced fields. Only a policy sets fields, so "critical"
// is a valid level here. Errors never quote a value or an unknown key, which
// may be a misplaced secret.
func NewSet(fields map[string]string) (Set, error) {
	s := Set{}
	for k, v := range fields {
		if !setKeys[k] {
			return nil, errors.New("only level, group, sound, icon and url may be set")
		}
		if k == "level" && !levels[v] {
			return nil, errors.New("level: not a valid level")
		}
		s[k] = v
	}
	return s, nil
}

// ErrInvalid marks input that must be answered with 400.
var ErrInvalid = errors.New("invalid push")

// Build makes a message from decoded sender input (a JSON object or query
// parameters). Only title, subtitle and body are used; every other field is
// dropped and counted. The policy's set is attached unchanged, so the sender
// can never override it. Errors wrap ErrInvalid and never contain content.
func Build(input map[string]any, lim Limits, set Set) (m Message, dropped int, err error) {
	type field struct {
		dst *string
		max int
	}
	fields := map[string]field{"title": {&m.Title, lim.Title}, "subtitle": {&m.Subtitle, lim.Subtitle}, "body": {&m.Body, lim.Body}}
	for k, v := range input {
		f, ok := fields[k]
		if !ok {
			dropped++
			continue
		}
		s, ok := v.(string)
		if !ok {
			return Message{}, 0, fmt.Errorf("%w: %s is not a string", ErrInvalid, k)
		}
		if len(s) > f.max {
			return Message{}, 0, fmt.Errorf("%w: %s is too long", ErrInvalid, k)
		}
		*f.dst = s
	}
	if m.Body == "" {
		return Message{}, 0, fmt.Errorf("%w: body is required", ErrInvalid)
	}
	m.Set = set
	return m, dropped, nil
}
