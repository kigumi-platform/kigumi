package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/server"
	"kigumi.sadman.xyz/kigumi/internal/session"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// configStateFile, in the audit directory, holds the hashes of kigumi.yml's
// settings at the last load, so the next load's event can say what changed.
const configStateFile = "config-state.json"

type configState struct {
	Hash     string            `json:"hash"`
	Sections map[string]string `json:"sections"`
	Values   map[string]any    `json:"values,omitempty"`
}

// configValues are the settings whose values core.config.load records,
// before and after, when they change, and all of them at the first load:
// the security and compliance controls of core, none of which can hold a
// secret, so that an auditor sees each one weakened. Plugins' settings
// may hold secrets and are only named. core.config.load declares each.
func configValues(cfg *config.Config) map[string]any {
	a := cfg.Audit
	sinks := []string{}
	for _, s := range a.Sinks {
		v := s.Plugin
		if s.MaxDelay != "" {
			v += " maxDelay=" + s.MaxDelay
		}
		sinks = append(sinks, v)
	}
	optBool := func(b *bool) any {
		if b == nil {
			return "unset"
		}
		return *b
	}
	orEmpty := func(s []string) []string {
		if s == nil {
			return []string{}
		}
		return s
	}
	return map[string]any{
		"audit.enabled":                 optBool(a.Enabled),
		"audit.onFailure":               a.OnFailure,
		"audit.maxSize":                 a.MaxSize,
		"audit.retentionDays":           a.RetentionDays,
		"audit.sourceIp":                a.SourceIP,
		"audit.sensitivePermissions":    orEmpty(a.SensitivePermissions),
		"audit.sinks":                   sinks,
		"audit.checkpoint.every":        a.Checkpoint.Every,
		"audit.checkpoint.interval":     a.Checkpoint.Interval,
		"auth.users":                    cfg.Auth.Users,
		"auth.unknownUsers":             cfg.Auth.UnknownUsers,
		"auth.sessions.idleTimeout":     cfg.Auth.Sessions.IdleTimeout,
		"auth.sessions.maxAge":          cfg.Auth.Sessions.MaxAge,
		"auth.sessions.maxPerUser":      cfg.Auth.Sessions.MaxPerUser,
		"auth.sessions.recentSignIn":    cfg.Auth.Sessions.RecentSignIn,
		"auth.credentials.ownerMaxIdle": cfg.Auth.Credentials.OwnerMaxIdle,
		"auth.credentials.ownerRefresh": cfg.Auth.Credentials.OwnerRefresh,
		"permissions.pluginAccess":      optBool(cfg.Permissions.PluginAccess),
		"permissions.required":          cfg.Permissions.Required,
		"permissions.delegation":        cfg.Permissions.Delegation,
		"server.trustedProxies":         orEmpty(cfg.Server.TrustedProxies),
		"server.contractCheck":          cfg.Server.ContractCheck,
		"plugins.assumeServiceAccounts": orEmpty(slices.Sorted(maps.Keys(cfg.AssumeServiceAccounts()))),
		"plugins.exportEvents":          orEmpty(slices.Sorted(maps.Keys(cfg.ExportEvents()))),
	}
}

// auditSessionEnded records a session that ended by itself.
func (c *Core) auditSessionEnded(x session.Session, why string) {
	c.mu.Lock()
	l := c.audit
	c.mu.Unlock()
	if l == nil {
		return
	}
	rec := audit.Record{Type: "core.session.expire", Outcome: "success",
		Actor:    specaudit.Actor{Type: "user", Sub: x.Identity.Subject, Groups: slices.Clone(x.Identity.Groups), Provider: x.Provider, Session: x.ID, Credential: &specaudit.Credential{Type: "session"}},
		Resource: &specaudit.Resource{Type: "session", ID: x.ID},
		Data:     map[string]any{"reason": why}}
	if err := l.Write(context.Background(), rec); err != nil {
		c.logger.Error("audit event not recorded", "type", rec.Type, "sub", x.Identity.Subject, "error", err)
	}
}

// auditConfigLoad records that core loaded kigumi.yml, what changed since
// the last load and the plugins it trusts, then keeps the hashes for the
// next load.
func (c *Core) auditConfigLoad() error {
	c.mu.Lock()
	l, reg := c.audit, c.reg
	c.mu.Unlock()
	if l == nil {
		return nil
	}
	path := filepath.Join(c.cfg.Audit.Dir, configStateFile)
	var last configState
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(b, &last); err != nil {
			c.logger.Warn("audit: the last config load's state cannot be read; every setting counts as changed", "path", path, "error", err)
			last = configState{}
		}
	}
	changed := []any{}
	for _, k := range slices.Sorted(maps.Keys(c.cfg.Sections)) {
		if last.Sections[k] != c.cfg.Sections[k] {
			changed = append(changed, k)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(last.Sections)) {
		if _, ok := c.cfg.Sections[k]; !ok {
			changed = append(changed, k)
		}
	}
	var trust []any
	if reg != nil {
		for _, p := range server.TrustRoot(reg) {
			trust = append(trust, p)
		}
	}
	data := map[string]any{"configHash": c.cfg.Hash, "changed": changed}
	if len(trust) > 0 {
		data["trustRoot"] = trust
	}
	rec := audit.Record{Type: "core.config.load", Outcome: "success", Actor: specaudit.Actor{Type: "system", Sub: "core"}, Data: data}
	// The sections' values may hold secrets: the event says which changed,
	// as data.changed does, in the shape every type's changes take.
	values := configValues(c.cfg)
	for _, k := range slices.Sorted(maps.Keys(values)) {
		// A state from before values were kept has none: the first load
		// after says what they are, as if they were added.
		if was, ok := last.Values[k]; !ok || fmt.Sprint(was) != fmt.Sprint(values[k]) {
			ch := specaudit.Change{Field: k, To: values[k]}
			if ok {
				ch.From = was
			}
			rec.Changes = append(rec.Changes, ch)
		}
	}
	for _, k := range changed[:min(len(changed), specaudit.MaxChanges-len(rec.Changes))] {
		rec.Changes = append(rec.Changes, specaudit.Change{Field: k.(string)})
	}
	if err := l.Write(context.Background(), rec); err != nil {
		return err
	}
	b, err = json.Marshal(configState{Hash: c.cfg.Hash, Sections: c.cfg.Sections, Values: values})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// auditSinkCapability is provided by plugins that keep the audit log
// somewhere else as well; core sends it to those audit.sinks names.
const (
	auditSinkCapability = "audit-sink.v1"
	auditSinkPath       = "/_kigumi/cap/audit-sink.v1/events"
)

// shipAudit starts sending the audit log to the plugins audit.sinks names,
// each of which must provide audit-sink.v1. A provider it does not name is
// sent nothing, and told so in the log.
func (c *Core) shipAudit(reg *registry.Registry) error {
	c.mu.Lock()
	l := c.audit
	c.mu.Unlock()
	named := map[string]bool{}
	var sinks []audit.Sink
	for _, s := range c.cfg.Audit.Sinks {
		named[s.Plugin] = true
		if !reg.Provides(s.Plugin, auditSinkCapability) {
			return fmt.Errorf("audit.sinks: %s does not provide %s", s.Plugin, auditSinkCapability)
		}
		maxDelay, batchWait := s.Durations()
		sinks = append(sinks, audit.Sink{Name: s.Plugin, Send: c.sendAudit(reg, s.Plugin), MaxDelay: maxDelay, BatchWait: batchWait})
	}
	for _, p := range reg.Providers(auditSinkCapability) {
		if !named[p] {
			c.logger.Warn("plugin provides audit-sink.v1 but audit.sinks does not name it: core sends it no audit events", "plugin", p)
		}
	}
	if l == nil {
		if len(sinks) > 0 {
			c.logger.Warn("audit.sinks is set but the audit trail is off (audit.enabled: false): nothing is sent")
		}
		return nil
	}
	return l.Ship(sinks...)
}

// sendAudit sends a batch to plugin name, if it is up.
func (c *Core) sendAudit(reg *registry.Registry, name string) func(context.Context, audit.Batch) error {
	return func(ctx context.Context, b audit.Batch) error {
		e, ok := reg.Get(name)
		if !ok {
			return fmt.Errorf("%s has not started", name)
		}
		switch st := reg.Status(name); st {
		case registry.StatusReady, registry.StatusDegraded:
		default:
			return fmt.Errorf("%s is %s", name, st)
		}
		return e.Client.Post(ctx, plugin.CoreCaller, auditSinkPath, b)
	}
}
