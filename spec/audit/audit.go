// Package audit is the audit event every kigumi audit trail holds: who did
// what to which resource, when, through which plugins, and how it ended. Core
// writes these events, for its own actions and for the plugins that report
// theirs, and the audit sinks (audit-sink.v1) store and forward them.
//
// An event is JSON matching Schema. Each emitter (core, on each replica)
// chains its events: an event's hash covers its canonical JSON, which holds
// the hash of the emitter's event before it, so a removed, reordered or
// edited event breaks the chain, and Chain finds where.
//
// The fields follow the Open Cybersecurity Schema Framework (OCSF) so a SIEM
// maps them one to one: OCSF names each field maps to.
package audit

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

// SchemaVersion is the version of the event's shape this package writes.
// Fields are only ever added, so a reader of version 1 reads any later one.
const SchemaVersion = 1

// Schema is the JSON Schema (2020-12) of an event.
//
//go:embed event.schema.json
var Schema []byte

// Classes are what an event is about: authentication, authorization (a
// permission decision), account_change, entity_management, api_activity
// and config_change (kigumi's own configuration). ToOCSF writes each as an
// OCSF class: Authentication (3002), Web Resource Access Activity (6004),
// Account Change (3001), Entity Management (3004), API Activity (6003) and
// Entity Management again.
var Classes = []string{"authentication", "authorization", "account_change", "entity_management", "api_activity", "config_change"}

// Outcomes are how an action ended: success; failure, when it was tried and
// failed; denied, when it was refused before it was tried, for want of a
// permission or a recent sign-in.
var Outcomes = []string{"success", "failure", "denied"}

// Severities are OCSF's, lowest first.
var Severities = []string{"info", "low", "medium", "high", "critical"}

// ActorTypes are who acted: a person (user), a service account, a plugin on
// its own behalf, nobody signed in (anonymous) or core itself (system).
var ActorTypes = []string{"user", "serviceaccount", "plugin", "anonymous", "system"}

// CredentialTypes are what the actor proved who they are with: a browser
// session, an API token, a command-line login, a token exchanged from a
// CI platform's (federation) or a plugin's own token.
var CredentialTypes = []string{"session", "token", "cli", "federation", "plugin"}

// Activities are what an action does to its resource, whatever its type
// (OCSF activity_id): create, read, update, delete, execute (start or act
// on something that runs), logon, logoff, or other. A type declares its
// activity, so a rule such as "every delete" needs no list of types.
var Activities = []string{"create", "read", "update", "delete", "execute", "logon", "logoff", "other"}

// MaxChanges is how many changes an event holds at most, and MaxChangeValue
// how long, as JSON, a value of one may be: a longer one is left out and the
// change marked Truncated.
const (
	MaxChanges     = 50
	MaxChangeValue = 1024
)

// CorrelationID matches what an event's correlationId may be.
var CorrelationID = regexp.MustCompile(`^[A-Za-z0-9._:~/-]{1,256}$`)

// Event is one audit event.
type Event struct {
	SchemaVersion int `json:"schemaVersion"`
	// ID is a ULID: unique, and sorting by it sorts by time.
	ID string `json:"id"`
	// Time is when the action ended, in UTC.
	Time time.Time `json:"time"`
	// Type is the audit type a contract or plugin declares, such as
	// workflow.run.start; Class and Severity are the type's unless the
	// emitter raised the severity.
	Type     string `json:"type"`
	Class    string `json:"class"`
	Outcome  string `json:"outcome"`
	Severity string `json:"severity"`
	// Reason is why it was denied or failed, a code such as
	// permission_denied or recent_sign_in_required.
	Reason string `json:"reason,omitempty"`
	// Activity is the type's activity, one of Activities; absent in events
	// written before types declared one.
	Activity string `json:"activity,omitempty"`
	// CorrelationID ties the events of one action that spans requests,
	// such as a workflow run's start, approvals and end.
	CorrelationID string    `json:"correlationId,omitempty"`
	Actor         Actor     `json:"actor"`
	Resource      *Resource `json:"resource,omitempty"`
	Source        *Source   `json:"source,omitempty"`
	Request       *Request  `json:"request,omitempty"`
	Emitter       Emitter   `json:"emitter"`
	// Data is what the type's schema allows, nothing else: never a secret
	// or a request's body.
	Data map[string]any `json:"data,omitempty"`
	// Changes are the fields the action changed, from and to: only fields
	// the type declares, and of a sensitive one only that it changed.
	Changes []Change `json:"changes,omitempty"`
	// PrevHash is the Hash of the emitter's event before this one, "" for
	// its first.
	PrevHash string `json:"prevHash"`
	Hash     string `json:"hash"`
}

// Actor is who acted, and the chain of plugins the action came through.
type Actor struct {
	Type string `json:"type"`
	// Sub is the actor's identity, such as user:default/alice,
	// serviceaccount:default/deploy-bot or plugin:default/catalog.
	Sub string `json:"sub,omitempty"`
	// Groups are the groups the actor was in when they acted.
	Groups []string `json:"groups,omitempty"`
	// Provider is the auth plugin that signed the actor in.
	Provider string `json:"provider,omitempty"`
	// Session is the id of the actor's session, never its token.
	Session    string      `json:"session,omitempty"`
	Credential *Credential `json:"credential,omitempty"`
	// Via are the plugins the action came through for the actor, the one
	// the actor called first: the plugin whose page called a capability,
	// say, then the capability's provider.
	Via []Hop `json:"via,omitempty"`
	// Withheld are the permissions core held back from the acting plugin
	// for the actor (plugins[].delegation).
	Withheld   []string    `json:"withheld,omitempty"`
	Federation *Federation `json:"federation,omitempty"`
}

// Credential is what the actor proved who they are with. ID names it, such
// as a token's id, never its secret.
type Credential struct {
	Type string `json:"type"`
	ID   string `json:"id,omitempty"`
}

// Change is one field an action changed. From is absent when the field was
// added, To when it was removed. Redacted says the field is sensitive, so
// its values are left out; Truncated that they were too long to keep.
type Change struct {
	Field     string `json:"field"`
	From      any    `json:"from,omitempty"`
	To        any    `json:"to,omitempty"`
	Redacted  bool   `json:"redacted,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Hop is a plugin an action came through, and the identity it acted as.
type Hop struct {
	Plugin  string `json:"plugin"`
	Subject string `json:"subject,omitempty"`
}

// Federation is the CI platform's token a service account's was exchanged
// for (token-exchange.v1).
type Federation struct {
	Issuer  string `json:"issuer"`
	Subject string `json:"subject"`
	JTI     string `json:"jti,omitempty"`
}

// Resource is what was acted on. Type is the kind of resource, such as
// entity, plugin, session or run; Kind, Namespace and Name name a catalog
// entity, ID anything else.
type Resource struct {
	Type      string `json:"type"`
	Kind      string `json:"kind,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name,omitempty"`
	ID        string `json:"id,omitempty"`
	// Owner is the resource's owner when the action was taken, an entity
	// ref such as group:default/platform, so the event stays its owner's
	// after the resource changes hands.
	Owner string `json:"owner,omitempty"`
}

// Source is where the request came from, as far as core can tell. IP may
// be shortened, or left out, as kigumi.yml says.
type Source struct {
	IP        string `json:"ip,omitempty"`
	UserAgent string `json:"userAgent,omitempty"`
}

// Request is the request the action was made in. Route is the pattern that
// answered, never a path holding ids or a query.
type Request struct {
	ID      string `json:"id,omitempty"`
	TraceID string `json:"traceId,omitempty"`
	Method  string `json:"method,omitempty"`
	Route   string `json:"route,omitempty"`
	// Status is the HTTP status the request was answered with, and
	// DurationMS how long answering took, in milliseconds.
	Status     int   `json:"status,omitempty"`
	DurationMS int64 `json:"durationMs,omitempty"`
}

// Emitter is who wrote the event: core or a plugin's name, the replica
// (Instance) and its count of events (Seq), from 1, with no gaps.
type Emitter struct {
	Name     string `json:"name"`
	Instance string `json:"instance"`
	Seq      uint64 `json:"seq"`
	// Reporter is the plugin that reported the event for the emitter to
	// write (POST /_kigumi/audit), "" for the emitter's own.
	Reporter string `json:"reporter,omitempty"`
}

// OCSF maps each field of an event, by its JSON path, to the OCSF
// attribute ToOCSF writes it as, in the classes that have that attribute.
// Every field is also kept as it is under unmapped.kigumi, the event whole.
var OCSF = map[string]string{
	"schemaVersion":            "unmapped.kigumi.schemaVersion",
	"id":                       "metadata.uid",
	"time":                     "time",
	"type":                     "metadata.event_code",
	"class":                    "class_uid",
	"outcome":                  "status_id",
	"severity":                 "severity_id",
	"reason":                   "status_code",
	"activity":                 "activity_id",
	"correlationId":            "metadata.correlation_uid",
	"actor":                    "actor",
	"actor.type":               "actor.user.type",
	"actor.sub":                "actor.user.uid",
	"actor.groups":             "actor.user.groups",
	"actor.provider":           "actor.idp.name",
	"actor.session":            "actor.session.uid",
	"actor.credential":         "actor.session",
	"actor.credential.type":    "auth_protocol",
	"actor.credential.id":      "actor.session.credential_uid",
	"actor.via":                "actor.invoked_by",
	"actor.via.plugin":         "actor.invoked_by",
	"actor.via.subject":        "unmapped.kigumi.actor.via",
	"actor.withheld":           "unmapped.kigumi.actor.withheld",
	"actor.federation":         "actor.idp",
	"actor.federation.issuer":  "actor.idp.uid",
	"actor.federation.subject": "actor.user.credential_uid",
	"actor.federation.jti":     "actor.session.uuid",
	"resource":                 "resources",
	"resource.type":            "resources.type",
	"resource.kind":            "resources.labels",
	"resource.namespace":       "resources.namespace",
	"resource.name":            "resources.name",
	"resource.id":              "resources.uid",
	"resource.owner":           "resources.owner.uid",
	"source":                   "src_endpoint",
	"source.ip":                "src_endpoint.ip",
	"source.userAgent":         "http_request.user_agent",
	"request":                  "http_request",
	"request.id":               "http_request.uid",
	"request.traceId":          "unmapped.kigumi.request.traceId",
	"request.method":           "http_request.http_method",
	"request.route":            "http_request.url.path",
	"request.status":           "unmapped.kigumi.request.status",
	"request.durationMs":       "duration",
	"emitter":                  "metadata.product",
	"emitter.name":             "metadata.product.feature.name",
	"emitter.instance":         "metadata.product.uid",
	"emitter.seq":              "metadata.sequence",
	"emitter.reporter":         "api.service.name",
	"data":                     "unmapped.kigumi.data",
	"changes":                  "unmapped.kigumi.changes",
	"changes.field":            "unmapped.kigumi.changes.field",
	"changes.from":             "unmapped.kigumi.changes.from",
	"changes.to":               "unmapped.kigumi.changes.to",
	"changes.redacted":         "unmapped.kigumi.changes.redacted",
	"changes.truncated":        "unmapped.kigumi.changes.truncated",
	"prevHash":                 "unmapped.kigumi.prevHash",
	"hash":                     "unmapped.kigumi.hash",
}

var compiled = sync.OnceValues(func() (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(Schema))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("urn:kigumi:audit-event", doc); err != nil {
		return nil, err
	}
	return c.Compile("urn:kigumi:audit-event")
})

// Validate returns an error unless raw is an event as Schema says.
func Validate(raw []byte) error {
	s, err := compiled()
	if err != nil {
		return err
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	return s.Validate(v)
}

// Seal sets e's PrevHash to prev and its Hash, and returns the event as
// JSON, ready to store.
func Seal(e *Event, prev string) ([]byte, error) {
	e.PrevHash = prev
	e.Hash = ""
	e.Time = e.Time.UTC()
	raw, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	h, err := Hash(raw)
	if err != nil {
		return nil, err
	}
	e.Hash = h
	return json.Marshal(e)
}

// Hash is the hash an event's JSON must hold: "sha256:" and the hex SHA-256
// of the event's canonical JSON (RFC 8785) without its hash field. It reads
// the JSON as it is, so fields this package does not know, written by a
// later version, are covered too.
func Hash(raw []byte) (string, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v map[string]any
	if err := d.Decode(&v); err != nil {
		return "", err
	}
	delete(v, "hash")
	var b bytes.Buffer
	if err := canonical(&b, v); err != nil {
		return "", err
	}
	sum := sha256.Sum256(b.Bytes())
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// canonical writes v as RFC 8785 JSON: object keys sorted, no white space,
// strings escaped only where JSON must be. Events hold integers only, so a
// number with a fraction or exponent is an error rather than a float
// written some other way than a verifier elsewhere would.
func canonical(b *bytes.Buffer, v any) error {
	switch v := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(v))
	case json.Number:
		n, err := strconv.ParseInt(string(v), 10, 64)
		if err != nil {
			u, uerr := strconv.ParseUint(string(v), 10, 64)
			if uerr != nil {
				return fmt.Errorf("number %s: events hold integers only", v)
			}
			b.WriteString(strconv.FormatUint(u, 10))
			return nil
		}
		b.WriteString(strconv.FormatInt(n, 10))
	case string:
		if !utf8.ValidString(v) {
			return errors.New("a string is not UTF-8")
		}
		b.WriteByte('"')
		for _, r := range v {
			switch r {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			case '\b':
				b.WriteString(`\b`)
			case '\f':
				b.WriteString(`\f`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			default:
				if r < 0x20 {
					fmt.Fprintf(b, `\u%04x`, r)
				} else {
					b.WriteRune(r)
				}
			}
		}
		b.WriteByte('"')
	case []any:
		b.WriteByte('[')
		for i, x := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := canonical(b, x); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		// RFC 8785 sorts by UTF-16 code units; for the ASCII names events
		// hold that is byte order. A name that is not ASCII is refused.
		for _, k := range keys {
			for i := 0; i < len(k); i++ {
				if k[i] >= 0x80 {
					return fmt.Errorf("field name %q is not ASCII", k)
				}
			}
		}
		slices.Sort(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := canonical(b, k); err != nil {
				return err
			}
			b.WriteByte(':')
			if err := canonical(b, v[k]); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	default:
		return fmt.Errorf("unexpected %T", v)
	}
	return nil
}

// Chain checks the events of any number of emitters, read in the order each
// wrote them (their files may interleave): every event's hash, that it holds
// the hash of its emitter's event before it, and that no seq is missing.
// The zero value is ready to use.
type Chain struct {
	last map[string]link
}

type link struct {
	seq  uint64
	hash string
}

// Add checks the next event and returns what is wrong with it, nil when
// nothing is. An event after a wrong one is checked against the wrong one,
// so one edit is reported once.
func (c *Chain) Add(raw []byte) error {
	var e struct {
		ID       string  `json:"id"`
		Emitter  Emitter `json:"emitter"`
		PrevHash string  `json:"prevHash"`
		Hash     string  `json:"hash"`
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("not an event: %v", err)
	}
	if c.last == nil {
		c.last = map[string]link{}
	}
	key := e.Emitter.Name + "/" + e.Emitter.Instance
	prev, seen := c.last[key]
	c.last[key] = link{e.Emitter.Seq, e.Hash}
	var problems []string
	if h, err := Hash(raw); err != nil {
		problems = append(problems, err.Error())
	} else if h != e.Hash {
		problems = append(problems, "its hash does not match its content: it was changed")
	}
	switch {
	case !seen && e.Emitter.Seq == 1 && e.PrevHash != "":
		problems = append(problems, "the first event of its emitter holds a previous hash")
	case seen && e.Emitter.Seq != prev.seq+1:
		problems = append(problems, fmt.Sprintf("seq %d follows %d: events are missing or out of order", e.Emitter.Seq, prev.seq))
	case seen && e.PrevHash != prev.hash:
		problems = append(problems, "its previous hash is not the hash of the event before it")
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("event %s (%s seq %d): %s", e.ID, key, e.Emitter.Seq, strings.Join(problems, "; "))
}
