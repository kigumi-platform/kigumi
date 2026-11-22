package manifest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// Events are the event types a plugin publishes through core's event hub
// (POST /_kigumi/events) and the ones it watches (GET /_kigumi/events).
// An event says that something changed, never what to do: whoever hears it
// asks the owner for the current state.
type Events struct {
	// Publishes are the types the plugin publishes; core takes no other
	// from it.
	Publishes []EventType `yaml:"publishes" json:"publishes,omitempty"`
	// Subscribes are the types the plugin may watch: each a type, or a
	// prefix of types ending in .*, such as catalog.*.
	Subscribes []string `yaml:"subscribes" json:"subscribes,omitempty"`
}

// Event type visibilities: who may watch events of a type.
const (
	// VisibilityPlugins is the default: only plugins that subscribe.
	VisibilityPlugins = "plugins"
	// VisibilityBrowser also lets the users and groups each event names
	// (to) hear it in their browsers, without its data.
	VisibilityBrowser = "browser"
)

// EventType is one type of event a plugin publishes, such as
// notifications.inbox.changed.v1.
type EventType struct {
	// Type is the event type, CloudEvents' type: the plugin's name, then
	// dot-separated words, then the version, such as
	// notifications.inbox.changed.v1.
	Type        string `yaml:"type" json:"type"`
	Description string `yaml:"description" json:"description"`
	// Visibility is plugins (the default) or browser.
	Visibility string `yaml:"visibility" json:"visibility,omitempty"`
	// Schema is a JSON Schema for the events' data; without one, events
	// of the type carry no data.
	Schema map[string]any `yaml:"schema" json:"schema,omitempty"`

	compiled *jsonschema.Schema
}

const (
	maxEventTypes    = 32
	maxSubscriptions = 32
	maxEventType     = 128
	maxEventDetail   = 200
)

var (
	// eventType is an event type: dotted lower-case words ending in a
	// version.
	eventType = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+\.v[1-9][0-9]*$`)
	// eventPrefix is the part of a subscription before its .*.
	eventPrefix = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)*$`)
)

// CoreEventPrefix starts the types of the events core publishes itself.
const CoreEventPrefix = "kigumi."

// Browser reports whether t's events may reach browsers.
func (t *EventType) Browser() bool { return t.Visibility == VisibilityBrowser }

// ValidateData checks an event's data against t's schema: data must be
// absent without one.
func (t *EventType) ValidateData(data json.RawMessage) error {
	if t.compiled == nil {
		if len(data) > 0 {
			return errors.New("the type has no schema, so its events carry no data")
		}
		return nil
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(orNull(data)))
	if err != nil {
		return fmt.Errorf("data is not JSON: %w", err)
	}
	if err := t.compiled.Validate(inst); err != nil {
		var ve *jsonschema.ValidationError
		if errors.As(err, &ve) {
			return errors.New(strings.Join(failures(ve), "; "))
		}
		return err
	}
	return nil
}

func orNull(data json.RawMessage) []byte {
	if len(data) == 0 {
		return []byte("null")
	}
	return data
}

// Publish is the type t of the plugin's that publishes it, if declared.
func (e *Events) Publish(t string) (*EventType, bool) {
	if e == nil {
		return nil, false
	}
	for i := range e.Publishes {
		if e.Publishes[i].Type == t {
			return &e.Publishes[i], true
		}
	}
	return nil, false
}

// MaySubscribe reports whether the plugin's subscriptions cover pattern, a
// type or a prefix of types ending in .*.
func (e *Events) MaySubscribe(pattern string) bool {
	if e == nil {
		return false
	}
	for _, s := range e.Subscribes {
		if CoversType(s, pattern) {
			return true
		}
	}
	return false
}

// CoversType reports whether the subscription sub (a type, or a prefix
// ending in .*) covers pattern (likewise).
func CoversType(sub, pattern string) bool {
	if prefix, ok := strings.CutSuffix(sub, ".*"); ok {
		return strings.HasPrefix(pattern, prefix+".")
	}
	return sub == pattern
}

// ValidSubscription reports whether s is a type or a prefix of types ending
// in .*.
func ValidSubscription(s string) bool {
	if prefix, ok := strings.CutSuffix(s, ".*"); ok {
		return len(s) <= maxEventType && eventPrefix.MatchString(prefix)
	}
	return len(s) <= maxEventType && eventType.MatchString(s)
}

func (e *Events) validate(name string, add func(string, ...any)) {
	if len(e.Publishes) > maxEventTypes {
		add("events.publishes: at most %d", maxEventTypes)
	}
	for i := range e.Publishes {
		t := &e.Publishes[i]
		switch {
		case len(t.Type) > maxEventType || !eventType.MatchString(t.Type):
			add("events.publishes[%d].type: must match %s, at most %d characters", i, eventType, maxEventType)
		case !strings.HasPrefix(t.Type, name+"."):
			add("events.publishes[%d].type: must start with the plugin's name, %s.", i, name)
		case slices.IndexFunc(e.Publishes, func(u EventType) bool { return u.Type == t.Type }) < i:
			add("events.publishes[%d].type: duplicate type %q", i, t.Type)
		}
		if n := utf8.RuneCountInString(t.Description); n < 1 || n > maxEventDetail {
			add("events.publishes[%d].description: must be 1 to %d characters", i, maxEventDetail)
		}
		switch t.Visibility {
		case "":
			t.Visibility = VisibilityPlugins
		case VisibilityPlugins, VisibilityBrowser:
		default:
			add("events.publishes[%d].visibility: must be %s or %s", i, VisibilityPlugins, VisibilityBrowser)
		}
		if t.Schema != nil {
			compiled, err := compileSchema(fmt.Sprintf("kigumi:///events/%d.json", i), t.Schema)
			if err != nil {
				add("events.publishes[%d].schema: %v", i, err)
			}
			t.compiled = compiled
		}
	}
	if len(e.Subscribes) > maxSubscriptions {
		add("events.subscribes: at most %d", maxSubscriptions)
	}
	for i, s := range e.Subscribes {
		if !ValidSubscription(s) {
			add("events.subscribes[%d]: must be an event type or a prefix of types ending in .*, such as catalog.*", i)
		} else if slices.Index(e.Subscribes, s) < i {
			add("events.subscribes[%d]: duplicate %q", i, s)
		}
	}
}

// compileSchema compiles a JSON Schema given as YAML decoded it.
// Compile compiles t's schema, as Validate does for a manifest's types,
// for types declared outside a manifest, such as core's own.
func (t *EventType) Compile() error {
	if t.Schema == nil {
		return nil
	}
	c, err := compileSchema("kigumi:///events/"+t.Type+".json", t.Schema)
	if err != nil {
		return fmt.Errorf("event type %s: schema: %w", t.Type, err)
	}
	t.compiled = c
	return nil
}

func compileSchema(url string, schema map[string]any) (*jsonschema.Schema, error) {
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, fmt.Errorf("not JSON-compatible: %w", err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	// A schema refers to nothing outside itself: no files on core's host,
	// no URLs.
	c.UseLoader(jsonschema.SchemeURLLoader{})
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	return c.Compile(url)
}
