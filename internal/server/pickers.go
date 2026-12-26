package server

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/identity"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

const (
	pickersPath      = "/_kigumi/pickers"
	pickerListPath   = "/_kigumi/cap/picker.v1/pickers"
	pickerListTTL    = time.Minute
	pickerListWait   = 3 * time.Second
	pickerCapability = "picker.v1"
)

// namedPicker is a named picker as pages get it from /_kigumi/pickers.
type namedPicker struct {
	Name   string              `json:"name"`
	Source string              `json:"source"`
	Params map[string][]string `json:"params"`
}

// pickerListing is what a picker.v1 provider declares of its pickers: for
// each id, its parameters and whether each takes several values.
type pickerListing map[string]map[string]bool

// pickerChecks holds the picker.v1 providers' listings, to check the named
// pickers against, and the problems already logged.
type pickerChecks struct {
	now func() time.Time

	mu       sync.Mutex
	listings map[string]cachedListing
	logged   map[string]bool
}

type cachedListing struct {
	listing pickerListing
	expires time.Time
}

func newPickerChecks() *pickerChecks {
	return &pickerChecks{now: time.Now, listings: map[string]cachedListing{}, logged: map[string]bool{}}
}

// listing is plugin's listing, nil when it cannot be had now: the plugin is
// not ready or does not answer. Failures are not cached.
func (s *server) pickerListing(ctx context.Context, plugin string) pickerListing {
	c := s.pickerChecks
	c.mu.Lock()
	hit, ok := c.listings[plugin]
	c.mu.Unlock()
	if ok && c.now().Before(hit.expires) {
		return hit.listing
	}
	e, ok := s.reg.Get(plugin)
	if !ok {
		return nil
	}
	switch s.reg.Status(plugin) {
	case registry.StatusReady, registry.StatusDegraded:
	default:
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, pickerListWait)
	defer cancel()
	var out struct {
		Items []struct {
			ID     string `json:"id"`
			Params []struct {
				Name     string `json:"name"`
				Multiple bool   `json:"multiple"`
			} `json:"params"`
		} `json:"items"`
	}
	if err := e.Client.GetJSONAs(ctx, coreCaller, pickerListPath, &out); err != nil {
		s.log.Debug("picker listing unavailable", "plugin", plugin, "err", err)
		return nil
	}
	listing := pickerListing{}
	for _, it := range out.Items {
		params := map[string]bool{}
		for _, p := range it.Params {
			params[p.Name] = p.Multiple
		}
		listing[it.ID] = params
	}
	c.mu.Lock()
	c.listings[plugin] = cachedListing{listing: listing, expires: c.now().Add(pickerListTTL)}
	c.mu.Unlock()
	return listing
}

// pickerProblem says what is wrong with p by listing, or "".
func pickerProblem(p config.Picker, listing pickerListing) string {
	_, id, _ := strings.Cut(p.Source, "/")
	params, ok := listing[id]
	if !ok {
		return "the plugin has no picker " + id
	}
	for _, k := range slices.Sorted(maps.Keys(p.Params)) {
		multiple, ok := params[k]
		switch {
		case !ok:
			return "picker " + id + " takes no parameter " + k
		case len(p.Params[k]) > 1 && !multiple:
			return "picker " + id + " takes one value for " + k
		}
	}
	return ""
}

// usablePickers is the named pickers that check out against their
// providers' listings, a provider that cannot be asked now counting as
// fine. A problem is logged once.
func (s *server) usablePickers(ctx context.Context) []namedPicker {
	out := []namedPicker{}
	if s.pickers == nil {
		return out
	}
	pickers := s.pickers()
	for _, name := range slices.Sorted(maps.Keys(pickers)) {
		p := pickers[name]
		plugin, _, _ := strings.Cut(p.Source, "/")
		if listing := s.pickerListing(ctx, plugin); listing != nil {
			if problem := pickerProblem(p, listing); problem != "" {
				key := name + "\x00" + problem
				c := s.pickerChecks
				c.mu.Lock()
				first := !c.logged[key]
				c.logged[key] = true
				c.mu.Unlock()
				if first {
					s.log.Warn("named picker left out", "picker", name, "source", p.Source, "problem", problem)
				}
				continue
			}
		}
		params := map[string][]string{}
		for k, v := range p.Params {
			params[k] = slices.Clone(v)
		}
		out = append(out, namedPicker{Name: name, Source: p.Source, Params: params})
	}
	return out
}

// handlePickers serves GET /_kigumi/pickers: the named pickers whose plugin
// the caller may access. A plugin that declares picker.v1 asks with its
// token, for the user whose X-Kigumi-Identity it forwards, as an engine
// checking a Workflow's picker fields does; without one, for itself, as
// the plugin may access its providers.
func (s *server) handlePickers(w http.ResponseWriter, r *http.Request) {
	var id *identity.Identity
	system := false // a trust-root plugin asking for itself: every picker
	if caller, ok := s.callerFromToken(r); ok {
		if !declares(caller, pickerCapability) {
			s.recordRefusal(r, caller.Name, pickerCapability, "", "capability_not_required")
			writeCapabilityNotRequired(w, caller, pickerCapability)
			return
		}
		if tok := r.Header.Get("X-Kigumi-Identity"); tok != "" {
			fwd, err := s.signer.VerifyFor(tok, caller.Name, time.Now())
			if err != nil {
				writeError(w, http.StatusUnauthorized, "invalid_identity", "invalid identity")
				return
			}
			id = &fwd
		} else if id, ok = s.unaskedIdentity(w, r, caller, pickerCapability, pickersPath); !ok {
			return
		}
		system = id == nil
	} else {
		var ok bool
		if id, ok = s.navIdentity(w, r); !ok {
			return
		}
	}
	items := s.usablePickers(r.Context())
	if s.perms() != nil && len(items) > 0 && !system {
		allowed, err := s.pickerPlugins(r.Context(), id, items)
		if err != nil {
			s.permissionFailed(w, err)
			return
		}
		items = slices.DeleteFunc(items, func(p namedPicker) bool {
			plugin, _, _ := strings.Cut(p.Source, "/")
			return !allowed[plugin]
		})
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

// pickerPlugins is which of the items' plugins id may access.
func (s *server) pickerPlugins(ctx context.Context, id *identity.Identity, items []namedPicker) (map[string]bool, error) {
	if id == nil {
		return nil, errNoIdentity
	}
	var names []string
	for _, p := range items {
		plugin, _, _ := strings.Cut(p.Source, "/")
		if !slices.Contains(names, plugin) {
			names = append(names, plugin)
		}
	}
	allowed, err := s.perms().Allowed(ctx, *id, names)
	if err != nil {
		return nil, fmt.Errorf("plugin access: %w", err)
	}
	return allowed, nil
}
