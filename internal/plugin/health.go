package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Condition is one aspect of a plugin's state it reports with its health,
// as Kubernetes' status conditions: Ready, or Synced (its caches have
// listed what they watch), or one of its own, such as SourcesSynced.
type Condition struct {
	Type   string `json:"type"`
	Status string `json:"status"` // True, False or Unknown
	// Reason is a CamelCase word for programs, Message a sentence for
	// people.
	Reason             string     `json:"reason,omitempty"`
	Message            string     `json:"message,omitempty"`
	LastTransitionTime *time.Time `json:"lastTransitionTime,omitempty"`
	// Severity is how bad being False is: Error ("", the default),
	// Warning or Info, as entity-status.v1's conditions say it.
	Severity string `json:"severity,omitempty"`
}

// Severities of a False condition.
const (
	SeverityError   = "Error"
	SeverityWarning = "Warning"
	SeverityInfo    = "Info"
)

// Problem says whether c is a problem to tell people of: False, and not
// Info.
func (c Condition) Problem() bool { return c.Status == "False" && c.Severity != SeverityInfo }

const (
	maxConditions       = 16
	maxConditionMessage = 500
	maxHealthBody       = 64 << 10
)

var (
	conditionType   = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,63}$`)
	conditionReason = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,63}$`)
)

// Probe is a health poll's answer. Answered is whether the plugin answered
// at all, so it is alive; Ready whether it answered 200, so it takes
// traffic. An answer of another status, such as 503 before its config is
// applied, is alive and not ready.
type Probe struct {
	Answered   bool
	Ready      bool
	Status     string
	Conditions []Condition
	// Replica is what the one that answered says of itself.
	Replica ReplicaInfo
	Err     error
}

// Configured reports whether the answer says the plugin has its config.
func (p Probe) Configured() bool {
	return slices.ContainsFunc(p.Conditions, func(c Condition) bool { return c.Type == "Configured" && c.Status == "True" })
}

// Probe polls the plugin's /_kigumi/health, each replica's when it has
// several.
func (c *Client) Probe(ctx context.Context) Probe {
	if c.set != nil {
		return c.probeAll(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.target.String()+"/_kigumi/health", nil)
	if err != nil {
		return Probe{Err: fmt.Errorf("plugin %s: %w", c.name, err)}
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Probe{Err: fmt.Errorf("plugin %s: GET /_kigumi/health: %w", c.name, err)}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxHealthBody))
	p := Probe{Answered: true, Ready: resp.StatusCode == http.StatusOK}
	var body struct {
		Status     string            `json:"status"`
		Conditions []json.RawMessage `json:"conditions"`
		Replica    json.RawMessage   `json:"replica"`
	}
	if json.Unmarshal(b, &body) == nil {
		p.Status = clip(body.Status, 200)
		p.Conditions = conditions(body.Conditions)
		if json.Unmarshal(body.Replica, &p.Replica) == nil {
			p.Replica.ID, p.Replica.Name = clip(p.Replica.ID, 64), clip(p.Replica.Name, 253)
		} else {
			p.Replica = ReplicaInfo{}
		}
	}
	if !p.Ready {
		p.Err = &StatusError{Code: resp.StatusCode, msg: fmt.Sprintf("plugin %s: GET /_kigumi/health: status %d: %s", c.name, resp.StatusCode, strings.TrimSpace(clip(string(b), maxErrorBody)))}
	}
	return p
}

// Health returns nil once the plugin is ready.
func (c *Client) Health(ctx context.Context) error {
	p := c.Probe(ctx)
	if p.Ready {
		return nil
	}
	if p.Err == nil {
		return errors.New("plugin " + c.name + ": not ready")
	}
	return p.Err
}

// conditions keeps the well-formed of raw, at most maxConditions, each
// type once: what a plugin reports is shown to admins, never trusted.
func conditions(raw []json.RawMessage) []Condition {
	var out []Condition
	seen := map[string]bool{}
	for _, r := range raw {
		if len(out) == maxConditions {
			break
		}
		var c Condition
		if json.Unmarshal(r, &c) != nil || !conditionType.MatchString(c.Type) || seen[c.Type] {
			continue
		}
		switch c.Status {
		case "True", "False", "Unknown":
		default:
			continue
		}
		if !conditionReason.MatchString(c.Reason) {
			c.Reason = ""
		}
		switch c.Severity {
		case SeverityWarning, SeverityInfo:
		default:
			c.Severity = "" // Error, or a word core does not know
		}
		c.Message = clip(c.Message, maxConditionMessage)
		seen[c.Type] = true
		out = append(out, c)
	}
	return out
}

// clip cuts s to n runes, without control characters.
func clip(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
