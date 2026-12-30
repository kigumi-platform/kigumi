package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/internal/entityref"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	apispec "kigumi.sadman.xyz/kigumi/spec"
)

// The event hub, as Kubernetes' API server has watches: plugins publish
// events (POST /_kigumi/events) in CloudEvents' form, core numbers each
// with a rising resource version and keeps the latest in a bounded window,
// and plugins and browsers watch from a version they hold (GET
// /_kigumi/events?watch=1), so a watcher that reconnects misses nothing
// still in the window. One older than the window is gone (410): the
// watcher asks the owner for the current state and watches from the head
// again. An event is a hint that something changed, never the state
// itself nor a command: whoever hears it asks the owner, with the owner's
// usual checks, so a lost or repeated event costs a request, never
// correctness.
//
// Plugins watch the types their manifest subscribes to, with data.
// Browsers watch the browser-visible events addressed to their user or one
// of their groups, without data. Users with core.events.watch may watch
// every event, with data, as the admin's events page does. Each stream
// re-checks its caller every beat and ends after streamFor anyway, so a
// signed-out caller stops hearing and a reconnecting one is checked
// afresh. The window lives in core's memory: a restart starts a new epoch,
// and versions of the old one are gone. With a database, every replica of core
// has the same window (eventlog.go), and versions outlive a restart.

const (
	eventsPath        = "/_kigumi/events"
	eventWatchersPath = "/_kigumi/events/watchers"
	eventTypesPath    = "/_kigumi/event-types"

	// eventsWatch lets a user watch and list every event, with its data.
	eventsWatch = manifest.CoreEventsWatch

	// streamRetry is how long a browser waits to open an ended stream again.
	streamRetry = 3 * time.Second
	// watchBuffer is how many events a watcher may fall behind; past that
	// its stream ends, and it reconnects from the last version it had.
	watchBuffer = 256
	// maxWatchersPerCaller and maxWatchers cap the streams open, for a
	// caller (a user, a credential or a plugin) and in all.
	maxWatchersPerCaller = 10
	maxWatchers          = 10000

	maxPublishBatch  = 500
	maxPublishBody   = 1 << 20
	maxEventData     = 16 << 10
	maxEventSubject  = 256
	maxEventID       = 128
	maxEventTargets  = 500
	maxEventFilters  = 32
	defaultEventList = 100
	maxEventList     = 1000

	// eventsSpecVersion is CloudEvents'.
	eventsSpecVersion = "1.0"
	// coreSource is the source of the events core publishes itself.
	coreSource = "kigumi"
)

// streamBeat is how often a stream sends a bookmark, under the idle
// timeouts of proxies on the way, and checks its caller. A variable for
// tests.
var streamBeat = 25 * time.Second

// streamFor is how long a stream lasts before core ends it, give or take a
// tenth, so streams opened together do not all come back at once. A
// variable for tests.
var streamFor = 10 * time.Minute

// EventsOptions size the hub's window: it keeps at most MaxEvents events,
// none older than Retention once newer ones arrive.
type EventsOptions struct {
	Retention time.Duration
	MaxEvents int
	// PublishRate bounds each plugin's events; nil is DefaultPublishRate,
	// and a zero PerMinute no limit.
	PublishRate *Rate
}

// Event hub defaults.
const (
	DefaultEventRetention = 15 * time.Minute
	DefaultMaxEvents      = 50000
)

// DefaultPublishRate is each plugin's default: 60,000 events a minute,
// 10,000 at once.
var DefaultPublishRate = Rate{PerMinute: 60000, Burst: 10000}

// cloudEvent is an event as watchers get it: CloudEvents 1.0 in JSON, with
// the hub's resource version as an extension.
type cloudEvent struct {
	SpecVersion     string          `json:"specversion"`
	ID              string          `json:"id"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Time            time.Time       `json:"time"`
	Subject         string          `json:"subject,omitempty"`
	DataContentType string          `json:"datacontenttype,omitempty"`
	Data            json.RawMessage `json:"data,omitempty"`
	TraceParent     string          `json:"traceparent,omitempty"`
	ResourceVersion string          `json:"resourceversion"`
}

// hubEvent is an event in the window.
type hubEvent struct {
	rv      uint64
	at      time.Time // when the hub took it, for the window
	ev      cloudEvent
	to      []string // who may hear it in a browser; empty for plugins only
	browser bool
	export  bool   // its type may leave kigumi
	full    []byte // ev, as plugins and admins get it
	bare    []byte // ev without data, as browsers get it
}

// hub is the window of events and the watchers.
type hub struct {
	opts  EventsOptions
	epoch string
	now   func() time.Time

	// shared is the log every replica of core adds to; nil is a hub of one
	// replica, whose window is all there is.
	shared *sharedLog

	mu     sync.Mutex
	loaded bool        // the window is there; at first only a shared log's is not
	head   uint64      // the latest version given
	gone   uint64      // the latest version dropped from the window
	events []*hubEvent // oldest first
	// watchers, and how many each caller has open.
	watchers map[*watcher]struct{}
	callers  map[string]int
	limit    *limiter
	closed   chan struct{}
	once     sync.Once

	published *prometheus.CounterVec
	refused   *prometheus.CounterVec
	dropped   prometheus.Counter
	expired   prometheus.Counter
}

// watcher is one open stream.
type watcher struct {
	caller string // the caps' key
	kind   string // plugin, user or admin
	who    string // the plugin's name or the identity's subject
	types  []string
	source string
	subj   string
	refs   map[string]bool // addressed: the user and groups it hears for
	export bool            // only the types that may leave kigumi
	data   bool
	since  time.Time
	ch     chan *hubEvent
	over   chan struct{} // closed when its stream is to end
	// ended has it hear no more: a version after one it missed would have it
	// come back from there. Guarded by hub.mu.
	ended bool
	// at is the latest version sent, for its lag.
	at uint64
}

// Watcher kinds.
const (
	watcherPlugin = "plugin"
	watcherUser   = "user"
	watcherAdmin  = "admin"
)

// EventHub is core's event hub, made before the server so core can end
// its streams as it shuts down (Close).
type EventHub struct{ h *hub }

// NewEventHub makes an empty hub with a new epoch.
func NewEventHub(opts EventsOptions) *EventHub { return &EventHub{newHub(opts, nil)} }

// Close ends every stream, core's events and those proxied to plugins, so
// the HTTP server need not wait for them. Call it as the server starts to
// shut down (http.Server.RegisterOnShutdown); a second call does nothing.
func (e *EventHub) Close() { e.h.close() }

// PluginStatusChanged is the type of core's event that a plugin moved to
// another status, its subject plugin:<name>.
const PluginStatusChanged = manifest.CoreEventPrefix + "plugin.status.changed.v1"

// CapabilityChanged is the type of core's event that other plugins than
// before serve a capability, its subject capability:<name>.
const CapabilityChanged = manifest.CoreEventPrefix + "capability.changed.v1"

// coreEventTypes are the types core publishes itself, as a manifest would
// declare them.
var coreEventTypes = []manifest.EventType{{
	Type:        PluginStatusChanged,
	Description: "A plugin moved to another status, such as from ready to unhealthy, as core's monitor saw it",
	Visibility:  manifest.VisibilityPlugins,
	Schema: map[string]any{
		"type": "object", "required": []any{"plugin", "from", "to"}, "additionalProperties": false,
		"properties": map[string]any{
			"plugin": map[string]any{"type": "string"},
			"from":   map[string]any{"type": "string", "enum": []any{"starting", "ready", "degraded", "unhealthy", "stopped"}},
			"to":     map[string]any{"type": "string", "enum": []any{"starting", "ready", "degraded", "unhealthy", "stopped"}},
		},
	},
}, {
	Type:        CapabilityChanged,
	Description: "Other plugins than before serve a capability: one was added, removed, went down or recovered",
	Visibility:  manifest.VisibilityPlugins,
	Schema: map[string]any{
		"type": "object", "required": []any{"capability", "providers"}, "additionalProperties": false,
		"properties": map[string]any{
			"capability": map[string]any{"type": "string"},
			"providers":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "The plugins that serve it now, none while nobody does"},
		},
	},
}}

// PublishCore publishes an event of core's own, of one of coreEventTypes.
func (e *EventHub) PublishCore(typ, subject string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		return
	}
	var b [16]byte
	_, _ = rand.Read(b[:])
	ev := &hubEvent{ev: cloudEvent{
		SpecVersion: eventsSpecVersion, ID: hex.EncodeToString(b[:]), Source: coreSource, Type: typ,
		Time: e.h.now().UTC(), Subject: subject, DataContentType: "application/json", Data: raw,
	}}
	if e.h.shared != nil {
		e.h.published.WithLabelValues(coreSource, typ).Inc()
		e.h.shared.addOwn(ev)
		return
	}
	_ = e.h.publish([]*hubEvent{ev})
}

func newHub(opts EventsOptions, now func() time.Time) *hub {
	if opts.Retention <= 0 {
		opts.Retention = DefaultEventRetention
	}
	if opts.MaxEvents <= 0 {
		opts.MaxEvents = DefaultMaxEvents
	}
	if opts.PublishRate == nil {
		opts.PublishRate = &DefaultPublishRate
	}
	if now == nil {
		now = time.Now
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	h := &hub{
		opts:     opts,
		epoch:    hex.EncodeToString(b[:]),
		loaded:   true,
		now:      now,
		watchers: map[*watcher]struct{}{},
		callers:  map[string]int{},
		limit:    newLimiter(*opts.PublishRate, now),
		closed:   make(chan struct{}),
		published: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_events_published_total",
			Help: "Events the hub took, by source and type.",
		}, []string{"source", "type"}),
		refused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kigumi_events_refused_total",
			Help: "Event publishes refused, by source and reason.",
		}, []string{"source", "reason"}),
		dropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_events_watchers_dropped_total",
			Help: "Watch streams ended because they fell too far behind.",
		}),
		expired: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kigumi_events_gone_total",
			Help: "Watches refused because their resource version left the window (410), so the watcher relists.",
		}),
	}
	return h
}

// collectors are the hub's metrics.
func (h *hub) collectors() []prometheus.Collector {
	return []prometheus.Collector{h.published, h.refused, h.dropped, h.expired, &hubCollector{h}}
}

// close ends every stream, as core shuts down, so the HTTP server need not
// wait for them; watchers reconnect to the next core and relist.
func (h *hub) close() { h.once.Do(func() { close(h.closed) }) }

// version is the resource version n of the hub's epoch. Callers hold h.mu,
// or the hub is not shared.
func (h *hub) version(n uint64) string { return version(h.epoch, n) }

func version(epoch string, n uint64) string { return epoch + "." + strconv.FormatUint(n, 10) }

// errGone is a resource version older than the window or of another epoch.
var errGone = errors.New("the resource version is gone: relist and watch from the version the list answers")

// badVersion is a resource version core never gave.
type badVersion string

func (v badVersion) Error() string {
	return fmt.Sprintf("resource version %q is not one core gave", string(v))
}

func parseVersion(v string) (epoch string, n uint64, err error) {
	epoch, num, ok := strings.Cut(v, ".")
	if n, err = strconv.ParseUint(num, 10, 64); !ok || err != nil {
		return "", 0, badVersion(v)
	}
	return epoch, n, nil
}

// publish adds evs to the window, numbered in order, and hands each to the
// watchers that hear it. An error is a shared log that is away: they may
// or may not be in it.
func (h *hub) publish(evs []*hubEvent) error {
	if h.shared != nil {
		if err := h.shared.add(evs); err != nil {
			return err
		}
	} else {
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, e := range evs {
			e.rv, e.at = h.head+1, h.now()
			h.addLocked(e)
		}
		h.trim()
	}
	for _, e := range evs {
		h.published.WithLabelValues(e.ev.Source, e.ev.Type).Inc()
	}
	return nil
}

// addLocked puts e, the next event, in the window. A watcher too far behind
// to take one is ended. Callers hold h.mu.
func (h *hub) addLocked(e *hubEvent) {
	h.head = e.rv
	e.ev.ResourceVersion = h.version(e.rv)
	e.full, _ = json.Marshal(e.ev)
	bare := e.ev
	bare.Data, bare.DataContentType, bare.TraceParent = nil, "", ""
	e.bare, _ = json.Marshal(bare)
	h.events = append(h.events, e)
	for w := range h.watchers {
		if w.ended || !w.hears(e) {
			continue
		}
		select {
		case w.ch <- e:
		default:
			w.end()
			h.dropped.Inc()
		}
	}
}

// trim drops events past the window: beyond MaxEvents, and older than
// Retention. A shared log says itself what is too old. Callers hold h.mu.
func (h *hub) trim() {
	h.trimCount()
	old, n := h.now().Add(-h.opts.Retention), 0
	for n < len(h.events) && h.events[n].at.Before(old) {
		n++
	}
	if n > 0 {
		h.cut(h.events[n-1].rv)
	}
}

func (h *hub) trimCount() {
	if over := len(h.events) - h.opts.MaxEvents; over > 0 {
		h.cut(h.events[over-1].rv)
	}
}

// cut drops the events up to version gone. Callers hold h.mu.
func (h *hub) cut(gone uint64) {
	if gone <= h.gone {
		return
	}
	n := sort.Search(len(h.events), func(i int) bool { return h.events[i].rv > gone })
	clear(h.events[:n])
	h.events, h.gone = h.events[n:], gone
}

// end has w's stream end. Callers hold hub.mu.
func (w *watcher) end() {
	if !w.ended {
		w.ended = true
		close(w.over)
	}
}

// watchHead adds w from the latest version, which it answers.
func (h *hub) watchHead(w *watcher) (from string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.loaded {
		return "", errLogAway
	}
	_, err = h.watch(w, h.head)
	return h.version(h.head), err
}

// watchFrom adds w from version v, and answers the events after it that w
// hears, which it must send before any on w.ch. It answers errGone when
// events after v have left the window, and errTooManyWatchers over the caps.
func (h *hub) watchFrom(w *watcher, v string) ([]*hubEvent, error) {
	epoch, n, err := parseVersion(v)
	if err != nil {
		return nil, err
	}
	try := func() ([]*hubEvent, bool, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !h.loaded || epoch != h.epoch || n > h.head {
			return nil, true, errGone
		}
		b, err := h.watch(w, n)
		return b, false, err
	}
	backlog, ahead, err := try()
	if ahead && h.shared != nil {
		// Another replica gave it, maybe a moment ago.
		if h.shared.catchUp() != nil {
			return nil, errLogAway
		}
		backlog, _, err = try()
	}
	return backlog, err
}

// watch adds w from version from of this epoch. Callers hold h.mu.
func (h *hub) watch(w *watcher, from uint64) ([]*hubEvent, error) {
	if from < h.gone || from > h.head {
		return nil, errGone
	}
	if len(h.watchers) >= maxWatchers || h.callers[w.caller] >= maxWatchersPerCaller {
		return nil, errTooManyWatchers
	}
	var backlog []*hubEvent
	i := sort.Search(len(h.events), func(i int) bool { return h.events[i].rv > from })
	for _, e := range h.events[i:] {
		if w.hears(e) {
			backlog = append(backlog, e)
		}
	}
	w.ch = make(chan *hubEvent, watchBuffer)
	w.over = make(chan struct{})
	w.since = h.now()
	w.at = from
	h.watchers[w] = struct{}{}
	h.callers[w.caller]++
	return backlog, nil
}

var errTooManyWatchers = errors.New("too many event streams are open")

// unwatch removes w.
func (h *hub) unwatch(w *watcher) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.watchers[w]; !ok {
		return
	}
	delete(h.watchers, w)
	if h.callers[w.caller]--; h.callers[w.caller] <= 0 {
		delete(h.callers, w.caller)
	}
}

// sent records that w has had everything up to version rv.
func (h *hub) sent(w *watcher, rv uint64) {
	h.mu.Lock()
	if rv > w.at {
		w.at = rv
	}
	h.mu.Unlock()
}

// bookmark answers the latest version, which w then has, unless events
// before it still wait for w, or it missed some.
func (h *hub) bookmark(w *watcher) (v string, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if w.ended || len(w.ch) > 0 || !h.loaded {
		return "", false
	}
	w.at = h.head
	return h.version(h.head), true
}

// list answers the latest events of the window that f hears, newest first,
// at most limit, and the head version; errLogAway before there is one.
func (h *hub) list(f *watcher, limit int) ([]*hubEvent, string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.loaded {
		return nil, "", errLogAway
	}
	var out []*hubEvent
	for i := len(h.events) - 1; i >= 0 && len(out) < limit; i-- {
		if f.hears(h.events[i]) {
			out = append(out, h.events[i])
		}
	}
	return out, h.version(h.head), nil
}

// hears reports whether w gets e.
func (w *watcher) hears(e *hubEvent) bool {
	if w.refs != nil {
		if !e.browser || !slices.ContainsFunc(e.to, func(r string) bool { return w.refs[r] }) {
			return false
		}
	}
	if w.export && !e.export {
		return false
	}
	if len(w.types) > 0 && !slices.ContainsFunc(w.types, func(t string) bool { return manifest.CoversType(t, e.ev.Type) }) {
		return false
	}
	if w.source != "" && e.ev.Source != w.source {
		return false
	}
	return w.subj == "" || e.ev.Subject == w.subj
}

// body is e as w gets it.
func (w *watcher) body(e *hubEvent) []byte {
	if w.data {
		return e.full
	}
	return e.bare
}

// watcherView is an open stream, as the admin's events page lists it.
type watcherView struct {
	Kind  string    `json:"kind"`
	Who   string    `json:"who"`
	Types []string  `json:"types,omitempty"`
	Since time.Time `json:"since"`
	// ResourceVersion is the latest version it has had, and Lag how many
	// versions the hub has given since.
	ResourceVersion string `json:"resourceVersion"`
	Lag             uint64 `json:"lag"`
}

// watcherViews are the open streams, and the latest version.
func (h *hub) watcherViews() ([]watcherView, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]watcherView, 0, len(h.watchers))
	for w := range h.watchers {
		out = append(out, watcherView{Kind: w.kind, Who: w.who, Types: w.types, Since: w.since, ResourceVersion: h.version(w.at), Lag: h.head - w.at})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Since.Equal(out[j].Since) {
			return out[i].Who < out[j].Who
		}
		return out[i].Since.Before(out[j].Since)
	})
	return out, h.version(h.head)
}

// hubCollector reports the hub's state at scrape time.
type hubCollector struct{ h *hub }

var (
	hubWatchersDesc = prometheus.NewDesc("kigumi_events_watchers", "Open watch streams, by kind of watcher.", []string{"kind"}, nil)
	hubWindowDesc   = prometheus.NewDesc("kigumi_events_window", "Events in the hub's window.", nil, nil)
	hubLagDesc      = prometheus.NewDesc("kigumi_events_watcher_lag_max", "The most versions any watcher is behind the head.", nil, nil)
	hubHeadDesc     = prometheus.NewDesc("kigumi_events_resource_version", "The latest resource version given.", nil, nil)
)

func (c *hubCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- hubWatchersDesc
	ch <- hubWindowDesc
	ch <- hubLagDesc
	ch <- hubHeadDesc
}

func (c *hubCollector) Collect(ch chan<- prometheus.Metric) {
	h := c.h
	h.mu.Lock()
	kinds := map[string]int{watcherPlugin: 0, watcherUser: 0, watcherAdmin: 0}
	var lag uint64
	for w := range h.watchers {
		kinds[w.kind]++
		lag = max(lag, h.head-w.at)
	}
	window, head := len(h.events), h.head
	h.mu.Unlock()
	for k, n := range kinds {
		ch <- prometheus.MustNewConstMetric(hubWatchersDesc, prometheus.GaugeValue, float64(n), k)
	}
	ch <- prometheus.MustNewConstMetric(hubWindowDesc, prometheus.GaugeValue, float64(window))
	ch <- prometheus.MustNewConstMetric(hubLagDesc, prometheus.GaugeValue, float64(lag))
	ch <- prometheus.MustNewConstMetric(hubHeadDesc, prometheus.GaugeValue, float64(head))
}

// ---- HTTP ----

// eventsCaller is who calls the hub's read endpoints: a plugin, with its
// token, or a person.
type eventsCaller struct {
	plugin *registry.Entry
	id     *identity.Identity
	admin  bool // the person holds core.events.watch
}

// eventsAuth authenticates a call to the hub's read endpoints. A plugin
// token is a plugin; anyone else is a person, never a guest, whose
// credential reaches core's API. It returns false after writing a
// response when the call must not proceed.
func (s *server) eventsAuth(w http.ResponseWriter, r *http.Request) (*eventsCaller, bool) {
	if p, ok := s.callerFromToken(r); ok {
		return &eventsCaller{plugin: p}, true
	}
	id, err := s.authenticate(r)
	if err != nil {
		s.authFailed(w, err)
		return nil, false
	}
	if id == nil || id.Guest {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to hear events")
		return nil, false
	}
	if !inScope(w, r.Method, id, scopeCore) {
		return nil, false
	}
	c := &eventsCaller{id: id}
	if s.perms() != nil {
		ok, err := s.granted(r.Context(), *id, eventsWatch)
		if err != nil {
			s.permissionFailed(w, err)
			return nil, false
		}
		c.admin = ok
	}
	return c, true
}

// eventFilter reads the filters of a list or watch, types (comma-separated
// types or prefixes ending in .*), source and subject, into a watcher for
// c. A plugin hears only types its manifest subscribes to; a person all
// of them with all=true, as an admin, else the browser-visible events
// addressed to them, without data. It returns false after writing a
// response.
func (s *server) eventFilter(w http.ResponseWriter, r *http.Request, c *eventsCaller) (*watcher, bool) {
	q := r.URL.Query()
	f := &watcher{source: q.Get("source"), subj: q.Get("subject")}
	if t := q.Get("types"); t != "" {
		f.types = strings.Split(t, ",")
		if len(f.types) > maxEventFilters {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("types: at most %d", maxEventFilters))
			return nil, false
		}
		for _, t := range f.types {
			if !manifest.ValidSubscription(t) {
				writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("types: %q is not an event type or a prefix of types ending in .*", t))
				return nil, false
			}
		}
	}
	switch {
	case c.plugin != nil && q.Get("exportable") == "true":
		if !s.settings().ExportEvents[c.plugin.Name] {
			writeError(w, http.StatusForbidden, "forbidden", "plugin "+c.plugin.Name+" may not export events: kigumi.yml has to let it (plugins[].exportEvents)")
			return nil, false
		}
		f.export = true
		f.caller, f.kind, f.who, f.data = "plugin:"+c.plugin.Name, watcherPlugin, c.plugin.Name, true
	case q.Get("exportable") == "true":
		writeError(w, http.StatusForbidden, "forbidden", "only plugins kigumi.yml lets export events may hear them all (plugins[].exportEvents)")
		return nil, false
	case c.plugin != nil:
		subs := c.plugin.Manifest.Events
		if len(f.types) == 0 {
			if subs == nil || len(subs.Subscribes) == 0 {
				writeError(w, http.StatusForbidden, "forbidden", "plugin "+c.plugin.Name+" subscribes to no event types (events.subscribes)")
				return nil, false
			}
			f.types = slices.Clone(subs.Subscribes)
		}
		for _, t := range f.types {
			if !subs.MaySubscribe(t) {
				writeError(w, http.StatusForbidden, "forbidden", fmt.Sprintf("plugin %s does not subscribe to %s (events.subscribes)", c.plugin.Name, t))
				return nil, false
			}
		}
		f.caller, f.kind, f.who, f.data = "plugin:"+c.plugin.Name, watcherPlugin, c.plugin.Name, true
	case q.Get("all") == "true":
		if !c.admin {
			writeError(w, http.StatusForbidden, "forbidden", "only users with "+eventsWatch+" may hear every event")
			return nil, false
		}
		f.caller, f.kind, f.who, f.data = callerKey(c.id), watcherAdmin, c.id.Subject, true
	default:
		f.caller, f.kind, f.who = callerKey(c.id), watcherUser, c.id.Subject
		f.refs = map[string]bool{c.id.Subject: true}
		for _, g := range c.id.Groups {
			f.refs[g] = true
		}
	}
	return f, true
}

// callerKey is the caps' key for a person: their credential, or them.
func callerKey(id *identity.Identity) string {
	if id.Credential != "" {
		return "credential:" + id.IdP + "/" + id.Credential
	}
	return "user:" + id.Subject
}

// handleEvents serves GET /_kigumi/events: with watch=true a stream of
// events, else the latest of the window.
func (s *server) handleEvents(w http.ResponseWriter, r *http.Request) {
	c, ok := s.eventsAuth(w, r)
	if !ok {
		return
	}
	f, ok := s.eventFilter(w, r, c)
	if !ok {
		return
	}
	if r.URL.Query().Get("watch") == "true" {
		s.watchEvents(w, r, c, f)
		return
	}
	if f.kind == watcherUser {
		writeError(w, http.StatusForbidden, "forbidden", "only plugins and users with "+eventsWatch+" may list events; others watch them (watch=true)")
		return
	}
	limit := defaultEventList
	if l := r.URL.Query().Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 0 || n > maxEventList {
			writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("limit is 0 to %d", maxEventList))
			return
		}
		limit = n
	}
	evs, head, err := s.hub.list(f, limit)
	if err != nil {
		eventsAway(w)
		return
	}
	items := make([]json.RawMessage, len(evs))
	for i, e := range evs {
		items[i] = e.full
	}
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "resourceVersion": head})
}

// watchEvents streams the events f hears as Server-Sent Events, from
// resourceVersion (or Last-Event-ID, as a browser reconnects) or else the
// head. A ready event opens the stream, saying the version it starts from;
// each event follows with its version as the SSE id; a bookmark every
// beat carries the head, so a watcher whose filter hears little still
// moves on. A version that left the window is 410 with resourceVersion in
// the query, as a plugin asks; from Last-Event-ID the stream starts at the
// head instead and ready says relist, as a browser cannot read a 410.
func (s *server) watchEvents(w http.ResponseWriter, r *http.Request, c *eventsCaller, f *watcher) {
	from, relist := r.URL.Query().Get("resourceVersion"), false
	asked := from != ""
	if !asked {
		from = r.Header.Get("Last-Event-ID")
	}
	var backlog []*hubEvent
	var err error
	if from != "" {
		backlog, err = s.hub.watchFrom(f, from)
		var bad badVersion
		switch {
		case asked && errors.Is(err, errGone):
			s.hub.expired.Inc()
			writeError(w, http.StatusGone, "gone", errGone.Error())
			return
		case asked && errors.As(err, &bad):
			writeError(w, http.StatusBadRequest, "bad_request", err.Error())
			return
		case errors.Is(err, errGone) || errors.As(err, &bad):
			from, relist = "", true
		}
	}
	if from == "" {
		from, err = s.hub.watchHead(f)
	}
	if errors.Is(err, errLogAway) {
		eventsAway(w)
		return
	}
	if err != nil {
		writeError(w, http.StatusTooManyRequests, "rate_limited", err.Error()+"; pages ask every so often instead")
		return
	}
	defer s.hub.unwatch(f)
	rc := http.NewResponseController(w)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func(format string, args ...any) bool {
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	ready, _ := json.Marshal(map[string]any{"resourceVersion": from, "relist": relist})
	if !send("retry: %d\nevent: ready\ndata: %s\n\n", streamRetry.Milliseconds(), ready) {
		return
	}
	emit := func(e *hubEvent) bool {
		if f.export && !s.settings().ExportEvents[f.who] {
			return false // a reload took plugins[].exportEvents away
		}
		if !send("id: %s\ndata: %s\n\n", e.ev.ResourceVersion, f.body(e)) {
			return false
		}
		s.hub.sent(f, e.rv)
		return true
	}
	for _, e := range backlog {
		if !emit(e) {
			return
		}
	}
	beat := time.NewTicker(streamBeat)
	defer beat.Stop()
	end := time.NewTimer(streamFor + time.Duration((mrand.Float64()*0.2-0.1)*float64(streamFor)))
	defer end.Stop()
	for {
		select {
		case e := <-f.ch:
			if !emit(e) {
				return
			}
		case <-beat.C:
			if !s.stillWatching(r, c) {
				return
			}
			v, ok := s.hub.bookmark(f)
			if !ok {
				continue
			}
			if !send("id: %s\nevent: bookmark\ndata: {\"resourceVersion\":%q}\n\n", v, v) {
				return
			}
		case <-f.over:
			return
		case <-end.C:
			return
		case <-s.hub.closed:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// stillWatching re-checks a stream's caller as it beats: the plugin is
// still registered with its token, or the person's credential still
// authenticates as them, without spending their rate limit.
func (s *server) stillWatching(r *http.Request, c *eventsCaller) bool {
	if c.plugin != nil {
		p, ok := s.callerFromToken(r)
		return ok && p.Name == c.plugin.Name
	}
	id, err := s.auth.Authenticate(r)
	return err == nil && id != nil && id.Subject == c.id.Subject
}

// eventsAway answers that the shared event log can't be reached.
func eventsAway(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "2")
	writeError(w, http.StatusServiceUnavailable, "unavailable", errLogAway.Error())
}

// publishedEvent is one event of a publish.
type publishedEvent struct {
	Type        string          `json:"type"`
	ID          string          `json:"id"`
	Subject     string          `json:"subject"`
	Time        *time.Time      `json:"time"`
	Data        json.RawMessage `json:"data"`
	TraceParent string          `json:"traceparent"`
	To          []string        `json:"to"`
}

// traceParent is W3C Trace Context's traceparent.
var traceParent = regexp.MustCompile(`^[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$`)

// handlePublishEvents serves POST /_kigumi/events: a plugin, with its
// token, publishes events of the types its manifest declares, all or none.
func (s *server) handlePublishEvents(w http.ResponseWriter, r *http.Request) {
	caller, ok := s.callerFromToken(r)
	if !ok {
		s.refusePluginToken(w, r)
		return
	}
	var in struct {
		Events []publishedEvent `json:"events"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPublishBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		s.hub.refused.WithLabelValues(caller.Name, "malformed").Inc()
		writeError(w, http.StatusBadRequest, "bad_request", "malformed body: "+err.Error())
		return
	}
	if len(in.Events) == 0 || len(in.Events) > maxPublishBatch {
		writeError(w, http.StatusBadRequest, "bad_request", fmt.Sprintf("events: 1 to %d", maxPublishBatch))
		return
	}
	now := s.hub.now().UTC()
	trace := r.Header.Get("traceparent")
	if !traceParent.MatchString(trace) {
		trace = ""
	}
	evs := make([]*hubEvent, len(in.Events))
	for i, p := range in.Events {
		e, reason, msg := s.checkPublished(caller, p, now, trace)
		if e == nil {
			s.hub.refused.WithLabelValues(caller.Name, reason).Inc()
			status := http.StatusBadRequest
			if reason == "not_declared" {
				status = http.StatusForbidden
			}
			writeError(w, status, map[bool]string{true: "event_type_not_declared", false: "bad_request"}[reason == "not_declared"], fmt.Sprintf("events[%d]: %s", i, msg))
			return
		}
		evs[i] = e
	}
	if retry, _ := s.hub.limit.takeN("plugin:"+caller.Name, len(evs)); retry > 0 {
		s.hub.refused.WithLabelValues(caller.Name, "rate_limited").Inc()
		w.Header().Set("Retry-After", strconv.Itoa(int(retry.Seconds()+0.999)))
		writeError(w, http.StatusTooManyRequests, "rate_limited", "the plugin publishes events faster than its limit allows")
		return
	}
	if err := s.hub.publish(evs); err != nil {
		s.hub.refused.WithLabelValues(caller.Name, "unavailable").Inc()
		eventsAway(w)
		return
	}
	out := make([]map[string]string, len(evs))
	for i, e := range evs {
		out[i] = map[string]string{"id": e.ev.ID, "resourceVersion": e.ev.ResourceVersion}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"items": out})
}

// checkPublished makes p, from caller, a hub event, or answers why not:
// a reason for the metric and a message.
func (s *server) checkPublished(caller *registry.Entry, p publishedEvent, now time.Time, trace string) (*hubEvent, string, string) {
	t, ok := caller.Manifest.Events.Publish(p.Type)
	if !ok {
		return nil, "not_declared", fmt.Sprintf("the plugin's manifest declares no event type %q (events.publishes)", p.Type)
	}
	if len(p.Data) > maxEventData {
		return nil, "invalid", fmt.Sprintf("data is at most %d bytes", maxEventData)
	}
	if string(p.Data) == "null" {
		p.Data = nil
	}
	if err := t.ValidateData(p.Data); err != nil {
		return nil, "invalid", "data: " + err.Error()
	}
	if len(p.Subject) > maxEventSubject || strings.ContainsFunc(p.Subject, unicode.IsControl) {
		return nil, "invalid", fmt.Sprintf("subject is at most %d characters, without control characters", maxEventSubject)
	}
	if p.ID == "" {
		var b [16]byte
		_, _ = rand.Read(b[:])
		p.ID = hex.EncodeToString(b[:])
	} else if len(p.ID) > maxEventID || strings.ContainsFunc(p.ID, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return nil, "invalid", fmt.Sprintf("id is at most %d characters, without spaces or control characters", maxEventID)
	}
	if p.TraceParent != "" {
		if !traceParent.MatchString(p.TraceParent) {
			return nil, "invalid", "traceparent is W3C Trace Context's, such as 00-<trace id>-<span id>-01"
		}
		trace = p.TraceParent
	}
	at := now
	if p.Time != nil {
		at = p.Time.UTC()
	}
	switch {
	case !t.Browser() && len(p.To) > 0:
		return nil, "invalid", fmt.Sprintf("to names who hears an event in a browser, and %s is for plugins (visibility %s)", p.Type, manifest.VisibilityPlugins)
	case t.Browser() && (len(p.To) == 0 || len(p.To) > maxEventTargets):
		return nil, "invalid", fmt.Sprintf("to names 1 to %d users, groups or service accounts, who hear it in their browsers", maxEventTargets)
	}
	if t.Export != nil {
		if msg := checkExportRefs(t.Export, p.Subject, p.Data); msg != "" {
			return nil, "invalid", msg
		}
	}
	for _, to := range p.To {
		ref, err := entityref.Parse(to, "")
		if err != nil || (ref.Kind != "user" && ref.Kind != "group" && ref.Kind != "serviceaccount") || ref.String() != to {
			return nil, "invalid", fmt.Sprintf("to: %q is not a full user, group or service account ref, such as user:default/alice", to)
		}
	}
	e := &hubEvent{
		ev: cloudEvent{
			SpecVersion: eventsSpecVersion, ID: p.ID, Source: caller.Name, Type: p.Type, Time: at,
			Subject: p.Subject, Data: p.Data, TraceParent: trace,
		},
		to:      slices.Clone(p.To),
		browser: t.Browser(),
		export:  t.Export != nil,
	}
	if len(p.Data) > 0 {
		e.ev.DataContentType = "application/json"
	}
	return e, "", ""
}

// checkExportRefs answers what is wrong with an event of a type that may
// leave kigumi (x): the entities it is about and the other refs it names
// must be full refs, so whoever delivers it can check them; "" for nothing.
// An event about no entity (no subject, or an empty field) is allowed: it
// is delivered to nobody, only told as something to read again.
func checkExportRefs(x *apispec.EventExport, subject string, data json.RawMessage) string {
	full := func(what, v string) string {
		if ref, err := entityref.Parse(v, ""); err != nil || ref.String() != v {
			return fmt.Sprintf("%s: %q is not a full entity ref, such as component:default/receipts (the type's export)", what, v)
		}
		return ""
	}
	if x.Entities == apispec.ExportSubject && subject != "" {
		if msg := full("subject", subject); msg != "" {
			return msg
		}
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(data, &fields) // checked against the schema already
	for _, path := range append([]string{x.Entities}, x.Refs...) {
		f, ok := apispec.ExportField(path)
		if !ok || fields[f] == nil {
			continue
		}
		var one string
		var many []string
		if json.Unmarshal(fields[f], &one) == nil {
			many = []string{one}
		} else if json.Unmarshal(fields[f], &many) != nil {
			continue // not text: the schema says what it is
		}
		for _, v := range many {
			if v == "" {
				continue
			}
			if msg := full(path, v); msg != "" {
				return msg
			}
		}
	}
	return ""
}

// handleEventWatchers serves GET /_kigumi/events/watchers: the open
// streams, for users with core.events.watch.
func (s *server) handleEventWatchers(w http.ResponseWriter, r *http.Request) {
	c, ok := s.eventsAuth(w, r)
	if !ok {
		return
	}
	if c.plugin != nil || !c.admin {
		writeError(w, http.StatusForbidden, "forbidden", "only users with "+eventsWatch+" may see who watches events")
		return
	}
	views, head := s.hub.watcherViews()
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": views, "resourceVersion": head})
}

// declaredEventType is an event type a plugin publishes, as its manifest
// declares it, with the plugin's name.
type declaredEventType struct {
	Plugin      string         `json:"plugin"`
	Type        string         `json:"type"`
	Description string         `json:"description"`
	Visibility  string         `json:"visibility"`
	Schema      map[string]any `json:"schema,omitempty"`
	// Contract is the capability whose contract declares the type, which
	// every provider of it may publish; "" for a plugin's own type.
	Contract string `json:"contract,omitempty"`
	// Export is how events of the type may leave kigumi; absent when
	// they may not.
	Export *apispec.EventExport `json:"export,omitempty"`
}

// handleEventTypes serves GET /_kigumi/event-types: every event type the
// plugins publish, and which plugins subscribe to it, to plugins and to
// users with core.events.watch. It is a list only: nothing depends on it.
func (s *server) handleEventTypes(w http.ResponseWriter, r *http.Request) {
	c, ok := s.eventsAuth(w, r)
	if !ok {
		return
	}
	if c.plugin == nil && !c.admin {
		writeError(w, http.StatusForbidden, "forbidden", "only plugins and users with "+eventsWatch+" may list event types")
		return
	}
	type item struct {
		declaredEventType
		Subscribers []string `json:"subscribers"`
	}
	items := []item{}
	var entries []*registry.Entry
	for _, st := range s.reg.States() {
		if e, ok := s.reg.Get(st.Name); ok && e.Manifest != nil && e.Manifest.Events != nil {
			entries = append(entries, e)
		}
	}
	add := func(plugin string, t manifest.EventType) {
		subs := []string{}
		for _, o := range entries {
			if o.Manifest.Events.MaySubscribe(t.Type) {
				subs = append(subs, o.Name)
			}
		}
		items = append(items, item{declaredEventType{Plugin: plugin, Type: t.Type, Description: t.Description, Visibility: t.Visibility, Schema: t.Schema, Contract: t.Contract, Export: t.Export}, subs})
	}
	for _, t := range coreEventTypes {
		add(coreSource, t)
	}
	for _, e := range entries {
		for _, t := range e.Manifest.Events.Publishes {
			add(e.Name, t)
		}
		for _, t := range e.Manifest.Events.Provided() {
			add(e.Name, *t)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].Type != items[j].Type {
			return items[i].Type < items[j].Type
		}
		return items[i].Plugin < items[j].Plugin
	})
	writeList(w, r, items, "cannot list event types")
}
