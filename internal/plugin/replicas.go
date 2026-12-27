package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// A plugin that runs elsewhere (plugins[].url) may run as several replicas.
// When its address is a name, core looks the name up and keeps each address
// it stands for apart: each has its own connections, health and config, and a
// request goes to one that is ready, the least busy first. A name with one
// address is one replica. An IP address, localhost, and a name reached
// through an HTTP proxy are not looked up: they are one place to call.

const (
	// lookupEvery is how often the name is looked up again, lookupAgain
	// while no address is known.
	lookupEvery   = 5 * time.Second
	lookupAgain   = 500 * time.Millisecond
	lookupTimeout = 5 * time.Second
	// outAfter is how many calls in a row may fail before a replica gets no
	// more for a while, from outMin, twice as long each time, to outMax.
	outAfter = 3
	outMin   = 5 * time.Second
	outMax   = time.Minute
	// freshEvery is every how many polls the health check opens a new
	// connection, to see whether one address leads to several replicas.
	freshEvery = 5
	maxNames   = 100
)

// LookupFunc finds the addresses of a host name.
type LookupFunc func(ctx context.Context, host string) ([]netip.Addr, error)

func lookupHost(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// Why a replica that answers gets no traffic.
const (
	HeldNew     = "New"               // core has not read its manifest and sent its config yet
	HeldVersion = "OtherVersion"      // it cannot stand in for the version that runs
	HeldRecords = "RecordsNotShared"  // it keeps its records in a file of its own, and is not the first
	HeldInvalid = "NotUsable"         // its manifest is not this plugin's, or its config does not fit
	HeldFailing = "ConnectionFailing" // calls to it fail, though it answers its health check
)

// The states of a replica.
const (
	ReplicaReady       = "ready"
	ReplicaNotReady    = "notReady"
	ReplicaUnreachable = "unreachable" // it does not answer
	ReplicaWaiting     = "waiting"     // it answers and gets no traffic, see the Held reasons
)

// ReplicaStates are all of them.
var ReplicaStates = []string{ReplicaReady, ReplicaNotReady, ReplicaUnreachable, ReplicaWaiting}

// ReplicaInfo is what a replica says of itself with its health, all optional.
type ReplicaInfo struct {
	// ID is new each time it starts, Name what people know it by.
	ID   string `json:"id"`
	Name string `json:"name"`
	// Started is when it did.
	Started time.Time `json:"started"`
	// OwnRecords says that it keeps its records where no other replica
	// sees them, as in a SQLite file, so only one may work.
	OwnRecords bool `json:"ownRecords"`
}

// ReplicaView is one replica, for admins.
type ReplicaView struct {
	Name    string    `json:"name"`
	State   string    `json:"state"`
	Version string    `json:"version,omitempty"`
	Since   time.Time `json:"since,omitzero"` // of State
	Started time.Time `json:"started,omitzero"`
	// Reason is why it waits, Message why it is not ready.
	Reason     string      `json:"reason,omitempty"`
	Message    string      `json:"message,omitempty"`
	Conditions []Condition `json:"conditions,omitempty"`
}

// Replica is one replica of a plugin. Its Client reaches only that one.
type Replica struct {
	*Client
	addr netip.Addr
	base *http.Transport
	set  *replicaSet
	busy atomic.Bool // see Work

	// Under set.mu.
	probe    Probe
	polled   bool
	state    string
	since    time.Time
	dup      bool                // another address of a replica already there
	known    map[string]struct{} // ids that took their config
	manifest *manifest.Manifest  // what the latest of them served
	held     string              // HeldVersion or HeldInvalid, as the latest was taken
	records  bool                // HeldRecords
	asked    bool                // core was told that only it is left (see Orphans)
	lastID   string
	wasID    string
	inFlight int
	fails    int
	out      time.Duration
	outUntil time.Time
}

// replicaSet is the replicas behind one address.
type replicaSet struct {
	name   string
	host   string
	port   string
	target *url.URL
	token  string
	lookup LookupFunc
	now    func() time.Time

	mu      sync.Mutex
	wraps   []func(http.RoundTripper) http.RoundTripper
	list    []*Replica // in the order found
	looked  time.Time
	looking chan struct{} // closed when the lookup under way ends
	lastErr error
	turn    int
	polls   int
	hidden  bool // one address leads to several replicas
}

// newReplicaSet is u's, or nil when u is one place to call.
func newReplicaSet(name string, u *url.URL, token string) *replicaSet {
	host := u.Hostname()
	if _, err := netip.ParseAddr(host); err == nil || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil
	}
	if p, err := http.ProxyFromEnvironment(&http.Request{URL: u}); err != nil || p != nil {
		return nil
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	return &replicaSet{name: name, host: host, port: port, target: u, token: token, lookup: lookupHost, now: time.Now}
}

// SetLookup replaces how the plugin's name is looked up, for tests. Call it
// before the client is used.
func (c *Client) SetLookup(f LookupFunc) {
	if c.set != nil {
		c.set.lookup = f
	}
}

// Replicated says whether the client tells the plugin's replicas apart.
func (c *Client) Replicated() bool { return c.set != nil }

// add is a new replica at a; s.mu is held.
func (s *replicaSet) add(a netip.Addr) {
	tr := transport()
	at := net.JoinHostPort(a.String(), s.port)
	d := net.Dialer{Timeout: dialTimeout, KeepAlive: 15 * time.Second}
	// The request keeps the name: TLS checks it, and the plugin sees it.
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) { return d.DialContext(ctx, network, at) }
	var rt http.RoundTripper = tr
	for _, w := range s.wraps {
		rt = w(rt)
	}
	s.list = append(s.list, &Replica{addr: a, base: tr, set: s, known: map[string]struct{}{},
		Client: &Client{name: s.name, target: s.target, token: s.token, http: &http.Client{Transport: rt}}})
}

// refresh looks the name up when that is due, one lookup at a time. It waits
// for the answer only while no address is known.
func (s *replicaSet) refresh(ctx context.Context) error {
	s.mu.Lock()
	every := lookupEvery
	if len(s.list) == 0 {
		every = lookupAgain
	}
	if s.looking == nil && (s.looked.IsZero() || s.now().Sub(s.looked) >= every) {
		done := make(chan struct{})
		s.looking = done
		go func() {
			lctx, cancel := context.WithTimeout(context.Background(), lookupTimeout)
			defer cancel()
			found, err := s.lookup(lctx, s.host)
			s.mu.Lock()
			defer s.mu.Unlock()
			s.looked, s.looking, s.lastErr = s.now(), nil, err
			if err == nil {
				s.follow(found)
			}
			close(done)
		}()
	}
	wait, empty := s.looking, len(s.list) == 0
	s.mu.Unlock()
	if !empty {
		return nil
	}
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case len(s.list) > 0:
		return nil
	case s.lastErr != nil:
		return fmt.Errorf("plugin %s: %w", s.name, s.lastErr)
	}
	return fmt.Errorf("plugin %s: its address has no IP address", s.name)
}

// follow makes found the replicas; s.mu is held. A name that has none, or
// that can't be looked up, keeps those it had: their health tells.
func (s *replicaSet) follow(found []netip.Addr) {
	found = family(found)
	if len(found) == 0 {
		return
	}
	s.list = slices.DeleteFunc(s.list, func(r *Replica) bool {
		if slices.Contains(found, r.addr) {
			return false
		}
		r.base.CloseIdleConnections() // its open requests go on
		return true
	})
	for _, a := range found {
		if !slices.ContainsFunc(s.list, func(r *Replica) bool { return r.addr == a }) {
			s.add(a)
		}
	}
}

// family is the addresses of one IP version, each once and in order: with
// both, each replica has one of each. It is the one with more, else IPv4.
func family(in []netip.Addr) []netip.Addr {
	var v4, v6 []netip.Addr
	for _, a := range in {
		if a = a.Unmap(); a.Is4() {
			v4 = append(v4, a)
		} else {
			v6 = append(v6, a)
		}
	}
	out := v4
	if len(v6) > len(v4) {
		out = v6
	}
	slices.SortFunc(out, netip.Addr.Compare)
	out = slices.Compact(out)
	return out[:min(len(out), maxNames)]
}

// poll asks each replica for its health and answers those there are.
func (c *Client) poll(ctx context.Context) ([]*Replica, error) {
	s := c.set
	if err := s.refresh(ctx); err != nil {
		return nil, err
	}
	s.mu.Lock()
	list := slices.Clone(s.list)
	s.polls++
	fresh := s.polls%freshEvery == 0
	s.mu.Unlock()
	probes := make([]Probe, len(list))
	var wg sync.WaitGroup
	for i, r := range list {
		wg.Go(func() {
			if fresh {
				r.base.CloseIdleConnections()
			}
			probes[i] = r.Client.Probe(ctx)
		})
	}
	wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, r := range list {
		r.probe, r.polled = probes[i], true
		if id := r.probe.Replica.ID; r.probe.Answered && id != "" && id != r.lastID {
			if id == r.wasID {
				s.hidden = true // it was another, and is this one again
			}
			r.wasID, r.lastID = r.lastID, id
		}
	}
	s.judge()
	return slices.Clone(s.list), nil
}

// judge says of each replica whether it is another address of one there,
// and whether its records keep it out; s.mu is held.
func (s *replicaSet) judge() {
	ids := map[string]bool{}
	var first *Replica // the oldest, of those that answer
	own := false
	for _, r := range s.list {
		r.dup, r.records = false, false
		if !r.probe.Answered {
			continue
		}
		in := r.probe.Replica
		if in.ID != "" {
			if r.dup = ids[in.ID]; r.dup {
				continue
			}
			ids[in.ID] = true
		}
		own = own || in.OwnRecords
		if first == nil || cmp.Or(in.Started.Compare(first.probe.Replica.Started), strings.Compare(in.ID, first.probe.Replica.ID)) < 0 {
			first = r
		}
	}
	for _, r := range s.list {
		r.records = own && r.probe.Answered && !r.dup && r != first
		if st, _ := r.stateLocked(); st != r.state {
			r.state, r.since = st, s.now()
		}
	}
}

// stateLocked is r's state and, when it waits, why.
func (r *Replica) stateLocked() (state, reason string) {
	switch {
	case !r.polled || !r.probe.Answered:
		return ReplicaUnreachable, ""
	case r.records:
		return ReplicaWaiting, HeldRecords
	case r.held != "":
		return ReplicaWaiting, r.held
	case !r.knownLocked():
		return ReplicaWaiting, HeldNew
	case !r.probe.Ready:
		return ReplicaNotReady, ""
	case r.set.now().Before(r.outUntil):
		return ReplicaWaiting, HeldFailing
	}
	return ReplicaReady, ""
}

func (r *Replica) knownLocked() bool {
	_, ok := r.known[r.probe.Replica.ID]
	return ok
}

// Take records that r, which served m, took its config, and why it gets no
// traffic: held, or "" when it does.
func (r *Replica) Take(m *manifest.Manifest, held string) {
	r.set.mu.Lock()
	defer r.set.mu.Unlock()
	if len(r.known) > 32 {
		clear(r.known)
	}
	r.known[r.probe.Replica.ID] = struct{}{}
	r.manifest, r.held, r.asked = m, held, false
	r.set.judge()
}

// Untaken are the replicas that need core to read their manifest and send
// their config: new ones, and those that are not ready as they have none.
func (c *Client) Untaken() []*Replica {
	s := c.set
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*Replica
	for _, r := range s.list {
		if r.probe.Answered && !r.dup && (!r.knownLocked() || !r.probe.Ready && !r.probe.Configured()) {
			out = append(out, r)
		}
	}
	return out
}

// Work runs f for r in the background, unless it still does so.
func (r *Replica) Work(f func()) {
	if !r.busy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer r.busy.Store(false)
		f()
	}()
}

// Successor is the manifest to go on with when no replica that answers
// serves version any more, nil while one does or none is known. Each is
// answered once, so that one core refuses is not tried forever.
func (c *Client) Successor(version string) *manifest.Manifest {
	s := c.set
	s.mu.Lock()
	defer s.mu.Unlock()
	var next *Replica
	for _, r := range s.list {
		if !r.probe.Answered || r.dup {
			continue
		}
		if r.manifest == nil || !r.knownLocked() {
			return nil // not known yet: it may serve it
		}
		if r.manifest.Version == version && r.held == "" {
			return nil
		}
		if r.held != HeldInvalid && !r.asked && (next == nil || r.held == "" && next.held != "") {
			next = r
		}
	}
	if next == nil {
		return nil
	}
	for _, r := range s.list {
		r.asked = true
	}
	return next.manifest
}

// Replicas are the plugin's replicas core knows, for what is read from each.
func (c *Client) Replicas() []*Replica {
	if c.set == nil {
		return nil
	}
	c.set.mu.Lock()
	defer c.set.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(c.set.list), func(r *Replica) bool { return r.dup || !r.probe.Answered })
}

// ReadyReplicas is how many take traffic, 1 when they are not told apart.
func (c *Client) ReadyReplicas() int {
	if c.set == nil {
		return 1
	}
	c.set.mu.Lock()
	defer c.set.mu.Unlock()
	n := 0
	for _, r := range c.set.list {
		if st, _ := r.stateLocked(); st == ReplicaReady && !r.dup {
			n++
		}
	}
	return n
}

// Label names r among the others: what it calls itself, else its address.
func (r *Replica) Label() string {
	r.set.mu.Lock()
	defer r.set.mu.Unlock()
	return r.labelLocked()
}

func (r *Replica) labelLocked() string {
	name := r.probe.Replica.Name
	if name == "" {
		return r.addr.String()
	}
	for _, o := range r.set.list {
		if o != r && !o.dup && o.probe.Replica.Name == name {
			return name + "@" + r.addr.String()
		}
	}
	return name
}

// heldMessages tell admins why a replica waits.
var heldMessages = map[string]string{
	HeldNew:     "Getting its config",
	HeldVersion: "Its version offers something else than the one that runs, so it takes over once that one is gone",
	HeldRecords: "The plugin keeps its records in a file of its own, so only one replica is used. Give it a PostgreSQL database to run several",
	HeldInvalid: "It isn't this plugin, or its config doesn't fit it. Core's log has the details",
	HeldFailing: "Calls to it fail, so it gets none for a while",
}

// Views are the plugin's replicas, by name; nil when they are not told apart.
func (c *Client) Views() []ReplicaView {
	if c.set == nil {
		return nil
	}
	s := c.set
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []ReplicaView{}
	for _, r := range s.list {
		if r.dup {
			continue
		}
		st, reason := r.stateLocked()
		v := ReplicaView{Name: r.labelLocked(), State: st, Since: r.since, Started: r.probe.Replica.Started, Reason: reason, Message: heldMessages[reason], Conditions: r.probe.Conditions}
		if st == ReplicaNotReady {
			v.Message = r.probe.Status
		}
		if r.manifest != nil && r.knownLocked() {
			v.Version = r.manifest.Version
		}
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b ReplicaView) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// probeAll is the plugin's health, from its replicas': it answers when one
// does, and is ready when one that takes traffic is.
func (c *Client) probeAll(ctx context.Context) Probe {
	list, err := c.poll(ctx)
	if err != nil {
		return Probe{Err: err}
	}
	s := c.set
	s.mu.Lock()
	defer s.mu.Unlock()
	list = slices.DeleteFunc(list, func(r *Replica) bool { return r.dup })
	var out Probe
	for _, r := range list {
		if out.Err == nil {
			out.Err = r.probe.Err
		}
		out.Answered = out.Answered || r.probe.Answered
	}
	ready := 0
	for _, r := range list {
		if st, _ := r.stateLocked(); st == ReplicaReady {
			ready++
		}
	}
	// Before core took any of them, whether one is ready is its own to say.
	fresh := !slices.ContainsFunc(list, func(r *Replica) bool { return r.manifest != nil })
	for _, r := range list {
		if ready == 0 && !fresh || !r.probe.Ready {
			continue
		}
		out.Ready, out.Err = true, nil
	}
	if i := slices.IndexFunc(list, func(r *Replica) bool { return r.probe.Answered && r.probe.Ready == out.Ready }); i >= 0 {
		out.Status = list[i].probe.Status
	}
	if !out.Ready && out.Err == nil && len(list) > 0 {
		out.Err = errors.New("plugin " + c.name + ": no replica takes traffic yet")
	}
	out.Conditions = s.conditionsLocked(list, ready)
	return out
}

// rank orders conditions by how bad they are.
func (c Condition) rank() int {
	switch {
	case c.Status == "False" && c.Severity == SeverityError || c.Status == "False" && c.Severity == "":
		return 4
	case c.Status == "False" && c.Severity == SeverityWarning:
		return 3
	case c.Status == "Unknown":
		return 2
	case c.Status == "False":
		return 1
	}
	return 0
}

// ConditionReplicas is core's own condition about a plugin's replicas.
const ConditionReplicas = "ReplicasReady"

// conditionsLocked are the replicas' conditions, each type as it is where it
// is worst, naming that replica, and core's own about them.
func (s *replicaSet) conditionsLocked(list []*Replica, ready int) []Condition {
	var out []Condition
	several := len(list) > 1
	for _, r := range list {
		for _, c := range r.probe.Conditions {
			if several && c.rank() > 0 && c.Message != "" {
				c.Message = r.labelLocked() + ": " + c.Message
			}
			i := slices.IndexFunc(out, func(x Condition) bool { return x.Type == c.Type })
			switch {
			case i < 0 && len(out) < maxConditions:
				out = append(out, c)
			case i >= 0 && c.rank() > out[i].rank():
				out[i] = c
			}
		}
	}
	if !several && !s.hidden {
		return out
	}
	c := Condition{Type: ConditionReplicas, Status: "True", Reason: "AllReady", Message: fmt.Sprintf("%d of %d replicas are ready", ready, len(list))}
	var kept, late []string
	for _, r := range list {
		switch st, why := r.stateLocked(); {
		case why == HeldRecords:
			kept = append(kept, r.labelLocked())
		case st != ReplicaReady && why != HeldNew && why != HeldVersion:
			late = append(late, r.labelLocked())
		}
	}
	switch {
	case len(kept) > 0:
		c.Status, c.Reason, c.Severity = "False", HeldRecords, SeverityError
		c.Message = heldMessages[HeldRecords] + ". Not used: " + strings.Join(kept, ", ")
	case s.hidden:
		c.Status, c.Reason, c.Severity = "False", "OneAddress", SeverityWarning
		c.Message = "Its address leads to several replicas that core can't tell apart, so not each gets its config and health checks. Use an address that lists every replica, such as a headless Service"
	case len(late) > 0:
		c.Status, c.Reason, c.Severity = "False", "SomeNotReady", SeverityWarning
		c.Message += ". Not ready: " + strings.Join(late, ", ")
	case ready < len(list):
		c.Reason = "Changing"
	}
	return append(out, c)
}

// pick is the replica for the next call, not the ones in not: the least busy
// of those that take traffic. When none does, one that answers may still be
// the best there is, else any.
func (s *replicaSet) pick(not *Replica) *Replica {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.turn++
	var best *Replica
	bestRank := 0
	for i := range s.list {
		r := s.list[(i+s.turn)%len(s.list)]
		if r == not {
			continue
		}
		rank := 1
		st, why := r.stateLocked()
		switch {
		case st == ReplicaReady && !r.dup:
			rank = 5
		case why == HeldRecords || why == HeldInvalid:
			// Never: it would work on records of its own.
			continue
		case why == HeldFailing:
			rank = 4
		case r.probe.Ready:
			rank = 3
		case r.probe.Answered:
			rank = 2
		}
		if best == nil || rank > bestRank || rank == bestRank && r.inFlight < best.inFlight {
			best, bestRank = r, rank
		}
	}
	if best != nil && not != nil && bestRank < 5 {
		return nil // a second try is only for one that works
	}
	if best != nil {
		best.inFlight++
	}
	return best
}

// result says how a call to r went. failed is one that did not reach it; one
// not counted, as the caller left, says nothing.
func (r *Replica) result(failed, counted bool) {
	r.set.mu.Lock()
	defer r.set.mu.Unlock()
	switch {
	case !counted:
	case !failed:
		r.fails, r.out, r.outUntil = 0, 0, time.Time{}
	default:
		if r.fails++; r.fails >= outAfter {
			r.fails = 0
			r.out = min(max(r.out*2, outMin), outMax)
			r.outUntil = r.set.now().Add(r.out)
		}
	}
}

func (r *Replica) left() {
	r.set.mu.Lock()
	defer r.set.mu.Unlock()
	r.inFlight--
}

// RoundTrip sends req to one of the replicas. One that can't be reached is
// tried again at another, once, when that can't do anything twice: nothing
// was sent, or the request only reads.
func (s *replicaSet) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := s.refresh(req.Context()); err != nil {
		closeBody(req)
		return nil, err
	}
	r := s.pick(nil)
	if r == nil {
		closeBody(req)
		return nil, fmt.Errorf("plugin %s: no replica to call", s.name)
	}
	body := holdBody(req)
	var sent atomic.Bool
	first := req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }}))
	if body != nil {
		first.Body = body
	}
	resp, err := r.send(first)
	if err == nil || req.Context().Err() != nil || body != nil && body.used() || sent.Load() && !(safe(req.Method) && !isTimeout(err)) {
		body.letGo()
		return resp, err
	}
	other := s.pick(r)
	if other == nil {
		body.letGo()
		return nil, err
	}
	second := req.Clone(req.Context())
	if body != nil {
		second.Body = body.again()
	}
	return other.send(second)
}

func (r *Replica) send(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	if err != nil {
		// The caller that leaves is not the replica's fault; core's time
		// limit for the answer, which has a cause of its own, is.
		cause := context.Cause(req.Context())
		r.result(true, cause == nil || !errors.Is(cause, context.Canceled))
		r.left()
		return nil, err
	}
	r.result(resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout, true)
	if resp.StatusCode == http.StatusSwitchingProtocols || resp.Body == nil {
		r.left() // the body is the connection, which ReverseProxy needs as it is
		return resp, nil
	}
	resp.Body = &countedBody{ReadCloser: resp.Body, left: sync.OnceFunc(r.left)}
	return resp, nil
}

func safe(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func closeBody(req *http.Request) {
	if req.Body != nil {
		req.Body.Close()
	}
}

// countedBody is an answer's body that says when the call is over.
type countedBody struct {
	io.ReadCloser
	left func()
}

func (b *countedBody) Close() error {
	defer b.left()
	return b.ReadCloser.Close()
}

// heldBody is a request's body that stays open, though the transport closes
// it, while it may be sent to another replica.
type heldBody struct {
	rc io.ReadCloser

	mu     sync.Mutex
	read   bool
	closed bool // asked to close while held
	free   bool
}

// holdBody is req's body, nil when it has none.
func holdBody(req *http.Request) *heldBody {
	if req.Body == nil || req.Body == http.NoBody {
		return nil
	}
	return &heldBody{rc: req.Body}
}

func (b *heldBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	b.read = true
	b.mu.Unlock()
	return b.rc.Read(p)
}

func (b *heldBody) Close() error {
	b.mu.Lock()
	hold := !b.free && !b.read
	b.closed = true
	b.mu.Unlock()
	if hold {
		return nil
	}
	return b.rc.Close()
}

func (b *heldBody) used() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.read
}

// letGo ends the holding: a Close that came goes through now.
func (b *heldBody) letGo() {
	if b == nil {
		return
	}
	b.mu.Lock()
	late := b.closed && !b.free && !b.read
	b.free = true
	b.mu.Unlock()
	if late {
		b.rc.Close()
	}
}

// again is the body for the second try, no longer held.
func (b *heldBody) again() io.ReadCloser {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.free = true
	return b.rc
}
