package server

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// clientKey is the context key of the request's client.
type clientKey struct{}

// client is where a request came from, as clientOf found it.
type client struct {
	ip string
	// unknownProxy is set when the request says it came through a proxy
	// (X-Forwarded-For) and core trusts none: the address is likely a
	// proxy's, shared by every caller behind it.
	unknownProxy bool
}

// clientOf finds where r came from. Its peer, unless the peer is one of
// trusted: then X-Forwarded-For names the client, read from the right, past
// every trusted proxy, so a caller cannot name an address of their choice
// by sending the header themselves.
func clientOf(r *http.Request, trusted []netip.Prefix) client {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(peer); err == nil {
		peer = host
	}
	forwarded := r.Header.Values("X-Forwarded-For")
	if len(trusted) == 0 {
		return client{ip: peer, unknownProxy: len(forwarded) > 0}
	}
	cur, err := netip.ParseAddr(peer)
	if err != nil {
		return client{ip: peer}
	}
	var hops []string
	for _, v := range forwarded {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0 && isTrusted(cur, trusted); i-- {
		hop, err := parseHop(strings.TrimSpace(hops[i]))
		if err != nil {
			break // a malformed hop: the last proxy's peer is the client
		}
		cur = hop
	}
	return client{ip: cur.String()}
}

// parseHop reads an X-Forwarded-For entry: an address, with a port or not.
func parseHop(s string) (netip.Addr, error) {
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap(), nil
	}
	a, err := netip.ParseAddr(s)
	return a.Unmap(), err
}

func isTrusted(a netip.Addr, trusted []netip.Prefix) bool {
	a = a.Unmap()
	for _, p := range trusted {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// withClient is r with its client, for clientIP.
func withClient(r *http.Request, trusted []netip.Prefix) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), clientKey{}, clientOf(r, trusted)))
}

// clientFrom is r's client as route found it; for a request that did
// not come through route, its peer.
func clientFrom(r *http.Request) client {
	if c, ok := r.Context().Value(clientKey{}).(client); ok {
		return c
	}
	return clientOf(r, nil)
}

// clientIP is the address the request came from, for the session's record,
// auth providers and the anonymous rate limit.
func clientIP(r *http.Request) string { return clientFrom(r).ip }
