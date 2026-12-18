package audit

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
)

// Hold is a legal hold: the events it covers are kept, in core's log and
// in the sinks that honour it, whatever their retention says, until it is
// released. Each field of its scope that is set must match; a hold with
// none covers every event. Holds are released, never deleted, so their
// history stays.
type Hold struct {
	// ID names it: hold- and hex.
	ID string `json:"id"`
	// Reason is why, as its placer wrote it, such as a case number.
	Reason string `json:"reason"`
	// Source is where it was placed: HoldAPI, the only one there is.
	Source    string    `json:"source"`
	Created   time.Time `json:"created"`
	CreatedBy string    `json:"createdBy"`

	// Actor covers the events of this actor, such as user:default/bob.
	Actor string `json:"actor,omitempty"`
	// Resource covers the events on this resource, or on what it owned:
	// an entity ref as ResourceRef names it, or a resource's id.
	Resource string `json:"resource,omitempty"`
	// Type covers the events of this type, or of the types a prefix
	// ending in * names.
	Type string `json:"type,omitempty"`
	// CorrelationID covers the events of one action.
	CorrelationID string `json:"correlationId,omitempty"`
	// From and To cover the events from From and before To.
	From *time.Time `json:"from,omitempty"`
	To   *time.Time `json:"to,omitempty"`
	// ReviewBy is when its placer means to review whether it is still
	// needed; past it, it is shown as overdue, and still holds.
	ReviewBy *time.Time `json:"reviewBy,omitempty"`

	Released      *time.Time `json:"released,omitempty"`
	ReleasedBy    string     `json:"releasedBy,omitempty"`
	ReleaseReason string     `json:"releaseReason,omitempty"`
}

// HoldAPI is the source of a hold placed through core's API. Holds are
// never placed in kigumi.yml: they take effect at once, record who placed
// them and why, and keep a matter's name out of git.
const HoldAPI = "api"

// MaxHoldReason is the longest reason a hold or its release may give.
const MaxHoldReason = 500

var (
	holdID   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	holdType = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}\*?$|^\*$`)
)

// CheckReason says what is wrong with the reason for a hold or its
// release, or nil: one line of 1 to MaxHoldReason characters.
func CheckReason(r string) error {
	if strings.TrimSpace(r) == "" || len([]rune(r)) > MaxHoldReason || strings.ContainsAny(r, "\r\n") {
		return fmt.Errorf("a reason is one line of 1 to %d characters", MaxHoldReason)
	}
	return nil
}

// Check says what is wrong with h's id, reason and scope, or nil.
func (h *Hold) Check() error {
	if !holdID.MatchString(h.ID) {
		return fmt.Errorf("id %q: lower-case letters, digits and -, at most 63", h.ID)
	}
	if err := CheckReason(h.Reason); err != nil {
		return err
	}
	if h.Type != "" && !holdType.MatchString(h.Type) {
		return fmt.Errorf("type %q: an event type, or a prefix of types ending in *", h.Type)
	}
	for _, s := range []string{h.Actor, h.Resource, h.CorrelationID} {
		if len(s) > 256 || strings.ContainsAny(s, "\r\n") {
			return errors.New("actor, resource and correlationId are one line of at most 256 characters")
		}
	}
	if h.From != nil && h.To != nil && !h.From.Before(*h.To) {
		return errors.New("from must be before to")
	}
	return nil
}

// Active reports whether h holds: it is not released.
func (h *Hold) Active() bool { return h.Released == nil }

// Covers reports whether h covers e, whether or not it is active.
func (h *Hold) Covers(e *Event) bool {
	if h.Actor != "" && h.Actor != e.Actor.Sub {
		return false
	}
	if h.Resource != "" {
		owner := ""
		if e.Resource != nil {
			owner = e.Resource.Owner
		}
		if h.Resource != ResourceRef(e.Resource) && h.Resource != owner {
			return false
		}
	}
	if h.Type != "" {
		if ok, _ := path.Match(h.Type, e.Type); !ok {
			return false
		}
	}
	if h.CorrelationID != "" && h.CorrelationID != e.CorrelationID {
		return false
	}
	if h.From != nil && e.Time.Before(*h.From) {
		return false
	}
	return h.To == nil || e.Time.Before(*h.To)
}

// ResourceRef names a resource as holds and searches match it: a catalog
// entity as kind:namespace/name, the kind in lower case as refs have it,
// else by its id, else its type.
func ResourceRef(r *Resource) string {
	switch {
	case r == nil:
		return ""
	case r.Kind != "" && r.Name != "":
		ns := r.Namespace
		if ns == "" {
			ns = "default"
		}
		return strings.ToLower(r.Kind) + ":" + ns + "/" + r.Name
	case r.ID != "":
		return r.ID
	}
	return r.Type
}

// ParseHoldTime reads a hold's time: RFC 3339, or a date, which is its
// midnight in UTC.
func ParseHoldTime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not RFC 3339 or a date such as 2026-12-31", s)
	}
	return t, nil
}
