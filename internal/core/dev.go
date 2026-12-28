package core

import (
	"context"
	"errors"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/server"
)

// SetDev has core tell its pages what kigumi dev is doing. Call it before
// Start.
func (c *Core) SetDev(state func() server.DevState) { c.dev = state }

// Rebuilt runs name's program as it is on disk now, and waits until it is
// ready. Its error, for people, is why it is not. A program that crashed, or
// was not there, starts at once rather than after its backoff.
func (c *Core) Rebuilt(ctx context.Context, name string) error {
	c.mu.Lock()
	p, reg := c.procs[name], c.reg
	c.mu.Unlock()
	if reg == nil {
		return errShuttingDown
	}
	before := restartsOf(reg, name)
	reg.ClearProblem(name)
	known := false
	c.wireMu.Lock()
	for _, u := range c.units {
		if u.name == name {
			known = true
			u.stale.Store(true) // its manifest and config anew, once it is up
			if p == nil {
				u.again()
			}
		}
	}
	c.wireMu.Unlock()
	if !known {
		return errors.New("it isn't in use: kigumi.yml was not applied")
	}
	started := p == nil || p.StartError() != nil // its first start, not counted as a restart
	if p != nil {
		if p.Running() {
			reg.MarkRequested(name)
		}
		if !p.Restart() {
			p.StartNow()
		}
	}
	timeout := time.NewTimer(c.readyTimeout)
	defer timeout.Stop()
	for {
		for _, d := range reg.Details() {
			if d.Name != name {
				continue
			}
			for _, cond := range d.Conditions {
				if cond.Type == registry.ConditionStarted && cond.Status == "False" {
					return errors.New(cond.Message)
				}
			}
			up := d.Status == registry.StatusReady || d.Status == registry.StatusDegraded
			if up && (started || d.Restarts > before) {
				return nil
			}
			if !up && d.Restarts > before+1 {
				return errors.New("it stops soon after it starts; its last log lines tell why")
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return errors.New("it runs but isn't ready; kigumi plugins status " + name + " tells why")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func restartsOf(reg *registry.Registry, name string) int {
	for _, d := range reg.Details() {
		if d.Name == name {
			return d.Restarts
		}
	}
	return 0
}
