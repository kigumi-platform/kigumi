package server

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"
)

const devPath = "/_kigumi/dev"

// Dev is what Options need while kigumi dev runs core.
type Dev struct {
	State   func() DevState
	BaseURL string // kigumi.yml's server.baseUrl
}

// DevState is what kigumi dev is doing (GET /_kigumi/dev).
type DevState struct {
	// Changed is when a plugin last came back changed, or core started.
	Changed time.Time
	Plugins []DevPlugin
}

// The states of a DevPlugin.
const (
	DevBuilding    = "building"
	DevBuildFailed = "build-failed"
	DevNotReady    = "not-ready"
	// These are kigumi.yml's.
	DevConfigRejected = "config-rejected"
	DevRestartNeeded  = "restart-needed"
)

// DevPlugin is a plugin that is being built or doesn't run as changed, or
// kigumi.yml when it isn't applied.
type DevPlugin struct {
	Name   string    `json:"name"`
	State  string    `json:"state"`
	Since  time.Time `json:"since"`
	Output string    `json:"output,omitempty"`
}

// handleDev tells open pages what kigumi dev is doing. It answers an age
// rather than a time, since the browser's clock may be another one, as
// through a tunnel to a remote machine.
func (s *server) handleDev(w http.ResponseWriter, r *http.Request) {
	if s.dev == nil {
		notFound(w)
		return
	}
	// The answer needs no sign-in, so a foreign name that resolves to this
	// computer must not get it: that is another site's page asking.
	if !s.localHost(r.Host) {
		writeError(w, http.StatusForbidden, "forbidden", "open kigumi at its own address")
		return
	}
	st := s.dev.State()
	if st.Plugins == nil {
		st.Plugins = []DevPlugin{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Age     int64       `json:"age"`
		Plugins []DevPlugin `json:"plugins"`
	}{time.Since(st.Changed).Milliseconds(), st.Plugins})
}

// localHost reports whether host, a request's, is this computer or the
// address kigumi.yml gives kigumi.
func (s *server) localHost(host string) bool {
	if u, err := url.Parse(s.dev.BaseURL); err == nil && u.Host != "" && u.Host == host {
		return true
	}
	name, _, err := net.SplitHostPort(host)
	if err != nil {
		name = host
	}
	if name == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(name)
	return err == nil && ip.IsLoopback()
}
