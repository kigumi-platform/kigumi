package core

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"kigumi.sadman.xyz/kigumi/internal/audit"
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
	if err := l.Write(context.Background(), rec); err != nil {
		return err
	}
	b, err = json.Marshal(configState{Hash: c.cfg.Hash, Sections: c.cfg.Sections})
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
