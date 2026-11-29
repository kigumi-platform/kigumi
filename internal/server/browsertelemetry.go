package server

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"

	"kigumi.sadman.xyz/kigumi/internal/browser"
	"kigumi.sadman.xyz/kigumi/internal/identity"
)

// browserTelemetryPath is where the UI's pages send their telemetry, OTLP/HTTP's
// /v1/traces and /v1/logs under it.
const browserTelemetryPath = "/_kigumi/telemetry/browser/v1"

// BrowserTelemetry is telemetry.browser for the server.
type BrowserTelemetry struct {
	// Sink takes what pages send.
	Sink *browser.Sink
	// SampleRatio is the share of page loads whose spans are sent.
	SampleRatio float64
	// Guests lets guests' pages send too.
	Guests bool
	// Rate limits each user's sends; zero is no limit.
	Rate Rate
}

// meTelemetry tells the UI shell what its pages send, for a user whose
// pages may.
type meTelemetry struct {
	Browser *meBrowser `json:"browser,omitempty"`
}

type meBrowser struct {
	// Endpoint is the base the page sends to, OTLP/HTTP's paths under it.
	Endpoint    string  `json:"endpoint"`
	SampleRatio float64 `json:"sampleRatio"`
}

// sendsBrowserTelemetry reports whether id's pages send telemetry: on, and
// id signed in, a guest only with telemetry.browser.guests.
func (s *server) sendsBrowserTelemetry(id *identity.Identity) bool {
	return s.browser != nil && id != nil && (!id.Guest || s.browser.Guests)
}

// meTelemetryFor is /_kigumi/me's telemetry for id; nil when id's pages
// send none.
func (s *server) meTelemetryFor(id *identity.Identity) *meTelemetry {
	if !s.sendsBrowserTelemetry(id) {
		return nil
	}
	return &meTelemetry{Browser: &meBrowser{Endpoint: browserTelemetryPath, SampleRatio: s.browser.SampleRatio}}
}

// fromPage reports whether r is a call a page of this site made while
// browser telemetry is on, whose trace core continues: the page sends
// traceparent only for page loads it samples. Fetch metadata says where
// the call came from; a caller that forges it chooses only its own trace.
func (s *server) fromPage(r *http.Request) bool {
	return s.browser != nil && s.browser.SampleRatio > 0 && r.Header.Get("Sec-Fetch-Site") == "same-origin"
}

// handleBrowserTelemetry takes a page's spans or log records, OTLP/HTTP: from pages of
// this site, of users whose pages may send, within their rate.
func (s *server) handleBrowserTelemetry(w http.ResponseWriter, r *http.Request) {
	signal := r.PathValue("signal")
	if s.browser == nil || (signal != browser.Traces && signal != browser.Logs) {
		notFound(w)
		return
	}
	sink := s.browser.Sink
	if !sameOrigin(r) {
		sink.Reject(browser.RejectCrossOrigin)
		writeError(w, http.StatusForbidden, "forbidden", "only pages of this site may send telemetry")
		return
	}
	id, err := s.authenticate(r)
	if err != nil {
		if writeRateLimited(w, err) {
			sink.Reject(browser.RejectRateLimited)
			return
		}
		s.authFailed(w, err)
		return
	}
	if !s.sendsBrowserTelemetry(id) {
		sink.Reject(browser.RejectUnauthenticated)
		writeError(w, http.StatusUnauthorized, "unauthenticated", "sign in to send telemetry")
		return
	}
	key := "user:" + id.Subject
	if id.Credential != "" {
		key = "credential:" + id.IdP + "/" + id.Credential
	}
	if retry, _ := s.browserLimit.take(key); retry > 0 {
		sink.Reject(browser.RejectRateLimited)
		writeRateLimited(w, &errRateLimited{retry})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, browser.MaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			sink.Reject(browser.RejectTooLarge)
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", "at most 64 KiB at once")
			return
		}
		sink.Reject(browser.RejectMalformed)
		writeError(w, http.StatusBadRequest, "bad_request", "could not read the body")
		return
	}
	ct := r.Header.Get("Content-Type")
	if err := sink.Accept(signal, ct, body, browser.Page{Plugin: s.pagePlugin(r)}); err != nil {
		if errors.Is(err, browser.ErrType) {
			sink.Reject(browser.RejectType)
			writeError(w, http.StatusUnsupportedMediaType, "unsupported_type", err.Error())
			return
		}
		sink.Reject(browser.RejectMalformed)
		writeError(w, http.StatusBadRequest, "bad_request", "not OTLP: "+err.Error())
		return
	}
	// OTLP/HTTP's answer: an empty Export*ServiceResponse, in the type
	// the page sent.
	w.Header().Set("Cache-Control", "no-store")
	if mt := mediaType(ct); mt == browser.TypeProtobuf {
		w.Header().Set("Content-Type", browser.TypeProtobuf)
		w.WriteHeader(http.StatusOK)
		return
	}
	w.Header().Set("Content-Type", browser.TypeJSON)
	_, _ = io.WriteString(w, "{}")
}

// pagePlugin is the plugin whose page sent r, by the path of its Referer,
// which the browser sets; "unknown" when there is none.
func (s *server) pagePlugin(r *http.Request) string {
	u, err := url.Parse(r.Referer())
	if err != nil || u.Path == "" || (u.Host != "" && u.Host != r.Host) {
		return "unknown"
	}
	if e, ok := s.reg.ByMount(u.Path); ok {
		return e.Name
	}
	return "unknown"
}

func mediaType(ct string) string {
	mt, _, _ := mime.ParseMediaType(ct)
	return mt
}
