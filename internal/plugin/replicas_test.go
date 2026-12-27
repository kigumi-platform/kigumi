package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// host is what replica i of a plugin answers, at 127.0.0.<i> and the port
// the others have too.
type host struct {
	ln      net.Listener
	srv     *httptest.Server
	calls   atomic.Int32
	configs atomic.Int32
	health  atomic.Pointer[Probe] // what its health check says
	handle  atomic.Pointer[http.HandlerFunc]
}

// names is a name's addresses, as DNS has them.
type names struct {
	mu  sync.Mutex
	ips []string
	err error
}

func (n *names) set(ips ...string) { n.mu.Lock(); defer n.mu.Unlock(); n.ips = ips }
func (n *names) lookup(context.Context, string) (out []netip.Addr, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, ip := range n.ips {
		out = append(out, netip.MustParseAddr(ip))
	}
	return out, n.err
}

func ip(i int) string { return fmt.Sprintf("127.0.0.%d", i+1) }

// hosts starts n replicas and a client that finds them.
func hosts(t *testing.T, n int) ([]*host, *names, *Client) {
	t.Helper()
	port := "0"
	var hs []*host
	dns := &names{}
	for i := range n {
		h := &host{}
		h.health.Store(&Probe{Ready: true, Status: "ok", Replica: ReplicaInfo{ID: fmt.Sprintf("id%d", i), Name: fmt.Sprintf("r%d", i), Started: time.Unix(int64(1000+i), 0)}})
		ln, err := net.Listen("tcp", net.JoinHostPort(ip(i), port))
		if err != nil {
			t.Skipf("no %s here: %v", ip(i), err)
		}
		_, port, _ = net.SplitHostPort(ln.Addr().String())
		h.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/_kigumi/health":
				p := h.health.Load()
				if !p.Ready {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
				json.NewEncoder(w).Encode(map[string]any{"status": p.Status, "conditions": p.Conditions, "replica": p.Replica})
			case "/_kigumi/config":
				h.configs.Add(1)
				w.WriteHeader(http.StatusNoContent)
			default:
				h.calls.Add(1)
				if f := h.handle.Load(); f != nil {
					(*f)(w, r)
					return
				}
				fmt.Fprint(w, r.Host)
			}
		}))
		h.srv.Listener.Close()
		h.srv.Listener = ln
		h.srv.Start()
		t.Cleanup(h.srv.Close)
		hs = append(hs, h)
		dns.ips = append(dns.ips, ip(i))
	}
	c, err := NewURLClient("p", "http://p.example:"+port, "tok")
	if err != nil {
		t.Fatal(err)
	}
	c.SetLookup(dns.lookup)
	return hs, dns, c
}

// take has every replica that answers take traffic.
func take(t *testing.T, c *Client) {
	t.Helper()
	if p := c.Probe(ctxTimeout(t, 5*time.Second)); !p.Answered {
		t.Fatal(p.Err)
	}
	for _, r := range c.Untaken() {
		r.Take(&manifest.Manifest{Name: "p", Version: "1"}, "")
	}
	c.Probe(ctxTimeout(t, 5*time.Second))
}

func call(t *testing.T, c *Client, method, body string) (string, error) {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = io.NopCloser(strings.NewReader(body)) // no GetBody: as a proxied request
	}
	req, _ := http.NewRequestWithContext(ctxTimeout(t, 5*time.Second), method, c.Target().String()+"/x", rd)
	resp, err := c.Transport().RoundTrip(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func stateOf(c *Client) string {
	var out []string
	for _, v := range c.Views() {
		s := v.Name + " " + v.State
		if v.Reason != "" {
			s += " " + v.Reason
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

func (c *Client) busyNow() (n int) {
	c.set.mu.Lock()
	defer c.set.mu.Unlock()
	for _, r := range c.set.list {
		n += r.inFlight
	}
	return n
}

// expire has the next call look the name up again.
func (c *Client) expire() { c.set.mu.Lock(); c.set.looked = time.Time{}; c.set.mu.Unlock() }

func TestReplicated(t *testing.T) {
	for u, want := range map[string]bool{"http://plugin:80": true, "https://plugin.example": true, "http://localhost:1": false, "http://127.0.0.1:1": false, "http://[::1]:1": false, "http://a.localhost": false} {
		c, err := NewURLClient("p", u, "")
		if err != nil || c.Replicated() != want {
			t.Errorf("%s: replicated %v, %v; want %v", u, c.Replicated(), err, want)
		}
	}
	if NewUnixClient("p", "/x", "").Replicated() {
		t.Error("a socket has replicas")
	}
}

// TestReplicasTraffic: only those that have their config take traffic, each
// a part of it, under the plugin's own name.
func TestReplicasTraffic(t *testing.T) {
	hs, dns, c := hosts(t, 3)
	dns.set(ip(0), ip(1))
	take(t, c)
	for range 10 {
		if b, err := call(t, c, "GET", ""); err != nil || !strings.HasPrefix(b, "p.example:") {
			t.Fatalf("%q, %v", b, err)
		}
	}
	if a, b := hs[0].calls.Load(), hs[1].calls.Load(); a != 5 || b != 5 {
		t.Errorf("calls: %d and %d, want 5 each", a, b)
	}

	// A third comes: it waits for its config.
	dns.set(ip(0), ip(1), ip(2))
	c.expire()
	eventually(t, 5*time.Second, "the third", func() bool {
		c.Probe(ctxTimeout(t, time.Second))
		return stateOf(c) == "r0 ready, r1 ready, r2 waiting New"
	})
	for range 6 {
		call(t, c, "GET", "")
	}
	if n := hs[2].calls.Load(); n != 0 {
		t.Errorf("a replica without its config got %d calls", n)
	}
	u := c.Untaken()
	if len(u) != 1 || u[0].Label() != "r2" {
		t.Fatalf("untaken: %v", u)
	}
	if err := u[0].PushConfig(ctxTimeout(t, time.Second), nil); err != nil || hs[2].configs.Load() != 1 || hs[0].configs.Load() != 0 {
		t.Errorf("config went to %d, %d: %v", hs[0].configs.Load(), hs[2].configs.Load(), err)
	}
	u[0].Take(&manifest.Manifest{Version: "1"}, "")
	if c.ReadyReplicas() != 3 {
		t.Errorf("%d ready", c.ReadyReplicas())
	}

	// It starts anew: its config is gone.
	p := *hs[2].health.Load()
	p.Replica.ID = "again"
	hs[2].health.Store(&p)
	c.Probe(ctxTimeout(t, time.Second))
	if len(c.Untaken()) != 1 || c.ReadyReplicas() != 2 {
		t.Errorf("after a restart: %s", stateOf(c))
	}

	// One goes; DNS that fails or is empty changes nothing.
	dns.set(ip(1))
	c.expire()
	eventually(t, 5*time.Second, "one left", func() bool { c.Probe(ctxTimeout(t, time.Second)); return stateOf(c) == "r1 ready" })
	for _, err := range []error{errors.New("no DNS"), nil} {
		dns.mu.Lock()
		dns.ips, dns.err = nil, err
		dns.mu.Unlock()
		c.expire()
		for range 3 {
			c.Probe(ctxTimeout(t, time.Second))
		}
		if _, err := call(t, c, "GET", ""); err != nil {
			t.Errorf("DNS away: %v", err)
		}
	}
	if n := c.busyNow(); n != 0 {
		t.Errorf("%d calls still counted", n)
	}
}

// TestReplicaFails: a call that can't reach a replica goes to another when
// that can't do anything twice, and the one that fails gets none for a while.
func TestReplicaFails(t *testing.T) {
	hs, _, c := hosts(t, 2)
	now := time.Now()
	var skew atomic.Int64
	c.set.now = func() time.Time { return now.Add(time.Duration(skew.Load())) }
	take(t, c)
	hang := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	})
	hs[0].handle.Store(&hang)

	// A write that was sent is not sent again.
	failed := 0
	for range 4 {
		if _, err := call(t, c, "POST", "hello"); err != nil {
			failed++
		}
	}
	if failed != 2 || hs[0].calls.Load() != 2 || hs[1].calls.Load() != 2 {
		t.Errorf("writes: %d failed, calls %d and %d; want 2, 2, 2", failed, hs[0].calls.Load(), hs[1].calls.Load())
	}
	for range 4 { // a read is
		if _, err := call(t, c, "GET", ""); err != nil {
			t.Errorf("read: %v", err)
		}
	}
	if s := stateOf(c); s != "r0 waiting ConnectionFailing, r1 ready" {
		t.Fatalf("after failures: %s", s)
	}
	was := hs[0].calls.Load()
	for range 4 {
		call(t, c, "GET", "")
	}
	if hs[0].calls.Load() != was {
		t.Error("a failing replica still gets calls")
	}
	skew.Store(int64(outMin + time.Second))
	hs[0].handle.Store(nil)
	for range 4 {
		call(t, c, "GET", "")
	}
	if hs[0].calls.Load() == was {
		t.Error("it gets none after its time is over")
	}

	// Nothing listens: even a write goes on, with its body.
	echo := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(w, r.Body) })
	hs[1].handle.Store(&echo)
	hs[0].srv.CloseClientConnections()
	hs[0].srv.Close()
	// A write on a connection it had open may have arrived, so it isn't
	// repeated; this is about new ones.
	for _, r := range c.set.list {
		r.base.CloseIdleConnections()
	}
	for range 4 {
		if b, err := call(t, c, "POST", "hello"); err != nil || b != "hello" {
			t.Errorf("write to a replica that is gone: %q, %v", b, err)
		}
	}
	p := c.Probe(ctxTimeout(t, 5*time.Second))
	if !p.Ready || !p.Answered || stateOf(c) != "r0 unreachable, r1 ready" && stateOf(c) != ip(0)+" unreachable, r1 ready" {
		t.Errorf("one gone: %+v, %s", p, stateOf(c))
	}
	hs[1].srv.CloseClientConnections()
	hs[1].srv.Close()
	if p := c.Probe(ctxTimeout(t, 5*time.Second)); p.Answered || p.Ready || p.Err == nil {
		t.Errorf("all gone: %+v", p)
	}
	if _, err := call(t, c, "GET", ""); err == nil {
		t.Error("a call with all gone works")
	}
	if n := c.busyNow(); n != 0 {
		t.Errorf("%d calls still counted", n)
	}
}

// TestReplicasOwnRecords: of replicas that keep records apart, the oldest
// works alone, and admins are told.
func TestReplicasOwnRecords(t *testing.T) {
	hs, _, c := hosts(t, 3)
	for i, h := range hs {
		p := *h.health.Load()
		p.Replica.OwnRecords = true
		p.Replica.Started = time.Unix(int64(1000-i), 0)
		h.health.Store(&p)
	}
	take(t, c)
	if s := stateOf(c); s != "r0 waiting RecordsNotShared, r1 waiting RecordsNotShared, r2 ready" {
		t.Error(s)
	}
	for range 6 {
		call(t, c, "GET", "")
	}
	if hs[2].calls.Load() != 6 {
		t.Errorf("the oldest got %d of 6 calls", hs[2].calls.Load())
	}
	p := c.Probe(ctxTimeout(t, 5*time.Second))
	i := slices.IndexFunc(p.Conditions, func(c Condition) bool { return c.Type == ConditionReplicas })
	if i < 0 || p.Conditions[i].Status != "False" || p.Conditions[i].Reason != HeldRecords || !strings.HasSuffix(p.Conditions[i].Message, "Not used: r0, r1") {
		t.Errorf("conditions %+v", p.Conditions)
	}
	// It can't be reached: no other works on records of its own.
	hs[2].srv.CloseClientConnections()
	hs[2].srv.Listener.Close()
	if _, err := call(t, c, "GET", ""); err == nil || hs[0].calls.Load()+hs[1].calls.Load() != 0 {
		t.Errorf("another took over at once: %v", err)
	}
}

// TestReplicasHealth: a plugin is ready while one replica is, with each
// condition as it is where it is worst.
func TestReplicasHealth(t *testing.T) {
	hs, _, c := hosts(t, 2)
	set := func(i int, ready bool, status string) {
		p := *hs[i].health.Load()
		p.Ready, p.Status = ready, "ok"
		p.Conditions = []Condition{{Type: "Synced", Status: status, Message: "m"}}
		if !ready {
			p.Status = "loading"
		}
		hs[i].health.Store(&p)
	}
	set(0, true, "True")
	set(1, false, "False")
	take(t, c)
	p := c.Probe(ctxTimeout(t, 5*time.Second))
	if !p.Ready || p.Status != "ok" || len(p.Conditions) != 2 || p.Conditions[0].Status != "False" || p.Conditions[0].Message != "r1: m" ||
		p.Conditions[1].Reason != "SomeNotReady" || p.Conditions[1].Message != "1 of 2 replicas are ready. Not ready: r1" {
		t.Errorf("%+v", p)
	}
	set(0, false, "False")
	if p = c.Probe(ctxTimeout(t, 5*time.Second)); p.Ready || !p.Answered || p.Status != "loading" {
		t.Errorf("none ready: %+v", p)
	}
	set(0, true, "True")
	set(1, true, "True")
	if p = c.Probe(ctxTimeout(t, 5*time.Second)); p.Conditions[1].Status != "True" || p.Conditions[1].Message != "2 of 2 replicas are ready" {
		t.Errorf("all ready: %+v", p)
	}
}

// TestReplicasOneAddress: several replicas behind one address are noticed,
// and one with two addresses counts once.
func TestReplicasOneAddress(t *testing.T) {
	hs, dns, c := hosts(t, 2)
	same := *hs[0].health.Load()
	hs[1].health.Store(&same)
	take(t, c)
	if s := stateOf(c); s != "r0 ready" || c.ReadyReplicas() != 1 {
		t.Errorf("one with two addresses: %s", s)
	}
	dns.set(ip(0))
	c.expire()
	n := 0
	var p Probe
	eventually(t, 5*time.Second, "a warning", func() bool {
		q := same
		q.Replica.ID = fmt.Sprintf("id%d", n%2)
		hs[0].health.Store(&q)
		n++
		p = c.Probe(ctxTimeout(t, time.Second))
		return slices.ContainsFunc(p.Conditions, func(c Condition) bool { return c.Reason == "OneAddress" })
	})
	if n < 3 {
		t.Errorf("a restart alone counts as another replica: after %d", n)
	}
}

func TestSuccessor(t *testing.T) {
	_, _, c := hosts(t, 2)
	c.Probe(ctxTimeout(t, 5*time.Second))
	v1, v2 := &manifest.Manifest{Version: "1"}, &manifest.Manifest{Version: "2"}
	rs := c.Untaken()
	rs[0].Take(v2, HeldVersion)
	if c.Successor("1") != nil {
		t.Error("a replica not known yet may be of the version that runs")
	}
	rs[1].Take(v1, "")
	if c.Successor("1") != nil {
		t.Error("the version that runs is there")
	}
	rs[1].Take(v2, HeldVersion)
	if c.Successor("1") != v2 {
		t.Error("the old version is gone")
	}
	if c.Successor("1") != nil {
		t.Error("asked again though core knows")
	}
}

func TestFamily(t *testing.T) {
	p := netip.MustParseAddr
	got := family([]netip.Addr{p("10.0.0.2"), p("::ffff:10.0.0.1"), p("fd00::1"), p("10.0.0.2")})
	if !slices.Equal(got, []netip.Addr{p("10.0.0.1"), p("10.0.0.2")}) {
		t.Errorf("%v", got)
	}
	if got = family([]netip.Addr{p("fd00::1")}); len(got) != 1 {
		t.Errorf("%v", got)
	}
}
