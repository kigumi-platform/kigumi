package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// OCSFVersion is the version of the Open Cybersecurity Schema Framework
// ToOCSF writes: 1.1.0, which SIEMs and data lakes that take OCSF accept,
// AWS Security Lake among them. Events keep to its attributes, so they are
// valid in every later 1.x version too.
const OCSFVersion = "1.1.0"

// ocsfClass is the OCSF class a kigumi class is written as.
type ocsfClass struct {
	uid, category int
	// key is OCSF's name of the class, such as api_activity; name its
	// caption.
	key, name string
	// activities are the class's activity ids for kigumi's activities;
	// any other is 99, Other.
	activities map[string]int
	// attrs are the optional attributes the class has, of those ToOCSF
	// writes.
	attrs map[string]bool
}

func attrSet(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

const (
	categoryIAM = 3
	categoryApp = 6
)

var categoryNames = map[int]string{categoryIAM: "Identity & Access Management", categoryApp: "Application Activity"}

var (
	authenticationClass = ocsfClass{uid: 3002, category: categoryIAM, key: "authentication", name: "Authentication",
		activities: map[string]int{"logon": 1, "logoff": 2},
		attrs:      attrSet("user", "service", "src_endpoint", "http_request", "session", "auth_protocol")}
	accountChangeClass = ocsfClass{uid: 3001, category: categoryIAM, key: "account_change", name: "Account Change",
		activities: map[string]int{"create": 1, "delete": 6},
		attrs:      attrSet("user", "src_endpoint", "http_request")}
	apiActivityClass = ocsfClass{uid: 6003, category: categoryApp, key: "api_activity", name: "API Activity",
		activities: map[string]int{"create": 1, "read": 2, "update": 3, "delete": 4},
		attrs:      attrSet("api", "resources", "src_endpoint", "http_request")}
)

// ocsfClasses are the OCSF classes kigumi's classes are written as. Every
// other action, a permission decision and a change to kigumi's own
// configuration among them, is an API Activity: of the OCSF classes, it
// holds who acted, the operation, what it was done to and how it ended in
// every OCSF version, where Web Resource Access Activity and Entity
// Management have no actor in OCSF 1.1.
var ocsfClasses = map[string]ocsfClass{
	"authentication":    authenticationClass,
	"account_change":    accountChangeClass,
	"authorization":     apiActivityClass,
	"entity_management": apiActivityClass,
	"api_activity":      apiActivityClass,
	"config_change":     apiActivityClass,
}

// ocsfClassOf is the OCSF class of class. A class this version does not
// know, from a newer core, is an API Activity, like any other action:
// sinks must not stop at it, and the event is whole under unmapped.
func ocsfClassOf(class string) ocsfClass {
	if c, ok := ocsfClasses[class]; ok {
		return c
	}
	return apiActivityClass
}

// OCSFClass is the OCSF class uid and name an event of class is written
// as, for docs.
func OCSFClass(class string) (int, string) {
	c := ocsfClassOf(class)
	return c.uid, c.name
}

// OCSFClassInfo is an OCSF class ToOCSF writes.
type OCSFClassInfo struct {
	UID int
	// Name is OCSF's name of the class, such as api_activity; Caption its
	// caption, such as API Activity.
	Name, Caption string
}

// OCSFClasses are the OCSF classes ToOCSF writes events as, by uid.
func OCSFClasses() []OCSFClassInfo {
	return []OCSFClassInfo{
		{accountChangeClass.uid, accountChangeClass.key, accountChangeClass.name},
		{authenticationClass.uid, authenticationClass.key, authenticationClass.name},
		{apiActivityClass.uid, apiActivityClass.key, apiActivityClass.name},
	}
}

// OCSFActivity is the OCSF activity id and caption an event of class and
// activity is written with, for docs.
func OCSFActivity(class, activity string) (int, string) {
	c := ocsfClassOf(class)
	id := 99
	if a := c.activities[activity]; a != 0 {
		id = a
	}
	return id, cmpOr(activityNames[c.uid][id], "Other")
}

// activityNames are the captions of the activity ids ToOCSF writes.
var activityNames = map[int]map[int]string{
	3002: {1: "Logon", 2: "Logoff"},
	3001: {1: "Create", 6: "Delete"},
	6003: {1: "Create", 2: "Read", 3: "Update", 4: "Delete"},
}

var severityIDs = map[string]int{"info": 1, "low": 2, "medium": 3, "high": 4, "critical": 5}
var severityNames = map[int]string{1: "Informational", 2: "Low", 3: "Medium", 4: "High", 5: "Critical"}

// ToOCSF returns raw, an event, as an OCSF event (OCSFVersion) in JSON. The
// event itself is kept whole, as it was signed, under unmapped.kigumi, so
// nothing is lost and its hash can still be checked: the OCSF attributes
// are for searching, the original is the record.
func ToOCSF(raw []byte) ([]byte, error) {
	var e Event
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, fmt.Errorf("not an audit event: %w", err)
	}
	c := ocsfClassOf(e.Class)
	activity, activityName := OCSFActivity(e.Class, e.Activity)
	sev := severityIDs[e.Severity]
	if sev == 0 {
		sev = 99
	}
	status := 1
	if e.Outcome != "success" {
		status = 2
	}
	o := map[string]any{
		"class_uid":     c.uid,
		"class_name":    c.name,
		"category_uid":  c.category,
		"category_name": categoryNames[c.category],
		"activity_id":   activity,
		"activity_name": activityName,
		"type_uid":      c.uid*100 + activity,
		"type_name":     c.name + ": " + activityName,
		"time":          e.Time.UnixMilli(),
		"severity_id":   sev,
		"severity":      cmpOr(severityNames[sev], "Other"),
		"status_id":     status,
		"status":        map[int]string{1: "Success", 2: "Failure"}[status],
		"metadata":      metadata(&e),
		"actor":         actor(&e),
		"unmapped":      map[string]any{"kigumi": json.RawMessage(raw)},
	}
	if e.Outcome == "denied" {
		o["status_detail"] = "denied"
	}
	if e.Reason != "" {
		o["status_code"] = e.Reason
	}
	if e.Request != nil && e.Request.DurationMS > 0 {
		o["duration"] = e.Request.DurationMS
	}
	if c.attrs["api"] {
		o["api"] = api(&e)
	}
	if c.attrs["user"] {
		o["user"] = subjectUser(&e, e.Class == "account_change")
	}
	if c.attrs["service"] {
		o["service"] = map[string]any{"name": "kigumi", "uid": e.Emitter.Instance}
	}
	if c.attrs["session"] && e.Actor.Session != "" {
		o["session"] = map[string]any{"uid": e.Actor.Session}
	}
	if c.attrs["auth_protocol"] && e.Actor.Credential != nil {
		o["auth_protocol"], o["auth_protocol_id"] = e.Actor.Credential.Type, 99
	}
	if c.attrs["src_endpoint"] {
		if ep := srcEndpoint(&e); ep != nil {
			o["src_endpoint"] = ep
		} else if c.uid == 6003 {
			// API Activity requires one; the address may not be kept
			// (audit.sourceIp) or there was none.
			o["src_endpoint"] = map[string]any{"name": "unknown"}
		}
	}
	if c.attrs["http_request"] {
		if h := httpRequest(&e); h != nil {
			o["http_request"] = h
		}
	}
	if c.attrs["resources"] && e.Resource != nil {
		o["resources"] = []any{resourceDetails(e.Resource)}
	}
	// As written: the event kept whole stays the bytes core wrote, < and &
	// included.
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(o); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

// FromOCSF returns the event an OCSF event of ToOCSF's holds whole, and
// whether line is one, so a copy kept as OCSF is checked as the log is.
// The OCSF attributes are made from that event; the hash covers it, not
// them.
func FromOCSF(line []byte) ([]byte, bool) {
	var o struct {
		ClassUID int `json:"class_uid"`
		Unmapped struct {
			Kigumi json.RawMessage `json:"kigumi"`
		} `json:"unmapped"`
	}
	if json.Unmarshal(line, &o) != nil || o.ClassUID == 0 || len(o.Unmapped.Kigumi) == 0 {
		return nil, false
	}
	return o.Unmapped.Kigumi, true
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func metadata(e *Event) map[string]any {
	product := map[string]any{"name": "kigumi", "vendor_name": "kigumi", "uid": e.Emitter.Instance}
	if e.Emitter.Name != "" {
		product["feature"] = map[string]any{"name": e.Emitter.Name}
	}
	m := map[string]any{"version": OCSFVersion, "product": product, "uid": e.ID, "event_code": e.Type,
		"sequence": e.Emitter.Seq, "log_name": "audit"}
	if e.CorrelationID != "" {
		m["correlation_uid"] = e.CorrelationID
	}
	return m
}

// user is an OCSF user of the actor: its ref, or what it is when it has
// none, such as system.
func user(a *Actor) map[string]any {
	u := map[string]any{"uid": cmpOr(a.Sub, a.Type), "type": a.Type,
		"type_id": map[string]int{"user": 1, "system": 3}[a.Type]}
	if u["type_id"] == 0 {
		u["type_id"] = 99
	}
	if _, name, ok := strings.Cut(a.Sub, "/"); ok {
		u["name"] = name
	}
	if len(a.Groups) > 0 {
		groups := make([]any, len(a.Groups))
		for i, g := range a.Groups {
			groups[i] = map[string]any{"uid": g}
		}
		u["groups"] = groups
	}
	if a.Federation != nil {
		u["credential_uid"] = a.Federation.Subject
	}
	return u
}

// subjectUser is the user an event is about: for an account change, the
// account changed when it names a user, else the actor.
func subjectUser(e *Event, account bool) map[string]any {
	if r := e.Resource; account && r != nil && strings.EqualFold(r.Kind, "User") && r.Name != "" {
		ref := "user:" + cmpOr(r.Namespace, "default") + "/" + r.Name
		return map[string]any{"uid": ref, "name": r.Name, "type": "user", "type_id": 1}
	}
	return user(&e.Actor)
}

func actor(e *Event) map[string]any {
	a := map[string]any{"user": user(&e.Actor)}
	session := map[string]any{}
	if e.Actor.Session != "" {
		session["uid"] = e.Actor.Session
	}
	if c := e.Actor.Credential; c != nil && c.ID != "" {
		session["credential_uid"] = c.ID
	}
	if f := e.Actor.Federation; f != nil && f.JTI != "" {
		session["uuid"] = f.JTI
	}
	if len(session) > 0 {
		a["session"] = session
	}
	idp := map[string]any{}
	if e.Actor.Provider != "" {
		idp["name"] = e.Actor.Provider
	}
	if f := e.Actor.Federation; f != nil {
		idp["uid"] = f.Issuer
	}
	if len(idp) > 0 {
		a["idp"] = idp
	}
	if len(e.Actor.Via) > 0 {
		a["invoked_by"] = e.Actor.Via[0].Plugin
	}
	return a
}

// api is the operation: the event's type, in the request it was made in.
func api(e *Event) map[string]any {
	a := map[string]any{"operation": e.Type}
	if e.Request != nil && e.Request.ID != "" {
		a["request"] = map[string]any{"uid": e.Request.ID}
	}
	if e.Emitter.Reporter != "" {
		a["service"] = map[string]any{"name": e.Emitter.Reporter}
	}
	return a
}

func srcEndpoint(e *Event) map[string]any {
	if e.Source == nil || e.Source.IP == "" {
		return nil
	}
	return map[string]any{"ip": e.Source.IP}
}

func httpRequest(e *Event) map[string]any {
	h := map[string]any{}
	if r := e.Request; r != nil {
		if r.ID != "" {
			h["uid"] = r.ID
		}
		if r.Method != "" {
			h["http_method"] = r.Method
		}
		if r.Route != "" {
			h["url"] = map[string]any{"path": r.Route}
		}
	}
	if e.Source != nil && e.Source.UserAgent != "" {
		h["user_agent"] = e.Source.UserAgent
	}
	if len(h) == 0 {
		return nil
	}
	return h
}

// ref is a resource's name for searching: an entity's kind:namespace/name,
// anything else's id.
func ref(r *Resource) string {
	if r.Kind != "" && r.Name != "" {
		return strings.ToLower(r.Kind) + ":" + cmpOr(r.Namespace, "default") + "/" + r.Name
	}
	return r.ID
}

func resourceDetails(r *Resource) map[string]any {
	d := map[string]any{"type": r.Type}
	if u := ref(r); u != "" {
		d["uid"] = u
	}
	if r.Name != "" {
		d["name"] = r.Name
	}
	if r.Namespace != "" {
		d["namespace"] = r.Namespace
	}
	if r.Kind != "" {
		d["labels"] = []any{r.Kind}
	}
	if r.Owner != "" {
		d["owner"] = map[string]any{"uid": r.Owner}
	}
	return d
}
