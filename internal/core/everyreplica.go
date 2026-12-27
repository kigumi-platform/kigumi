package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"kigumi.sadman.xyz/kigumi/internal/audit"
	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/registry"
	"kigumi.sadman.xyz/kigumi/internal/server"
	"kigumi.sadman.xyz/kigumi/internal/store"
	specaudit "kigumi.sadman.xyz/kigumi/spec/audit"
)

// A reload or a restart of a plugin reaches every replica of core that shares
// the database, one replica at a time, this one first. A restart begins with
// the replicas whose plugin is not ready, so it never takes down the only one
// that is. The next replica has its turn once the plugins that restarted are
// ready again, so there is always a replica to take requests. When they are not
// ready in time the rest of the replicas are left as they are: what broke here
// would break there.

// turnWait is how long a reload or restart waits for one under way.
const turnWait = 2 * time.Minute

// othersNotAsked is the answer's text while the database is away.
const othersNotAsked = "the database is unavailable, so the other replicas of core were not asked"

func newCommandResults() *prometheus.CounterVec {
	v := prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kigumi_replica_commands_total", Help: "Reloads and plugin restarts this core had other replicas do, by kind and how they did."}, []string{"kind", "state"})
	for _, k := range []store.CommandKind{store.CommandReload, store.CommandRestart} {
		for _, s := range server.ReplicaStates {
			v.WithLabelValues(string(k), s)
		}
	}
	return v
}

// did is what one replica did, as it answers the one that asked.
type did struct {
	server.ReplicaResult
	// Halt leaves the replicas after it as they are. Its message is then why.
	Halt bool `json:"halt,omitempty"`
	// reason is the audit event's when it is not done.
	reason string
}

func failed(format string, args ...any) did {
	return did{ReplicaResult: server.ReplicaResult{State: server.ReplicaFailed, Message: fmt.Sprintf(format, args...)}, reason: "not_done"}
}

// ReloadEveryReplica is Reload for this replica and then each other one, which
// reads its own kigumi.yml. A file this replica rejects changes nothing on any
// replica. by is who asked.
func (c *Core) ReloadEveryReplica(ctx context.Context, by string) (*server.Reload, error) {
	t, every, err := c.beginEveryReplica(ctx, store.CommandReload, "", by)
	if err != nil {
		return nil, err
	}
	if t == nil {
		res, err := c.Reload(ctx)
		var bad *server.RejectedConfig
		switch {
		case errors.As(err, &bad):
			bad.EveryReplica = every
		case err == nil:
			res.EveryReplica = every
		}
		return res, err
	}
	defer t.End()
	others := c.otherReplicas(&every)
	release := t.Hold()
	self, res, err := c.reloadSelf(ctx)
	release()
	var bad *server.RejectedConfig
	switch {
	case errors.As(err, &bad):
		// Most likely the others have the same file. "Nothing was changed"
		// then holds for all of them.
		self.Halt, self.Message = true, "its kigumi.yml has problems"
		c.askOthers(t, &every, store.CommandReload, others, c.noteSelf(&every, self))
		bad.EveryReplica = every
		return nil, err
	case err != nil:
		return nil, err
	}
	c.askOthers(t, &every, store.CommandReload, others, c.noteSelf(&every, self))
	res.EveryReplica = every
	return res, nil
}

// restartEveryReplica is restartPlugin for each replica, those whose plugin is
// not ready first. With onlyNotReady the others are left as they are.
func (c *Core) restartEveryReplica(ctx context.Context, name, by string, onlyNotReady bool) (server.EveryReplica, error) {
	if !c.managedPlugin(name) {
		return server.EveryReplica{}, server.ErrNotManaged
	}
	t, every, err := c.beginEveryReplica(ctx, store.CommandRestart, name, by)
	if err != nil {
		return every, err
	}
	if t == nil {
		if onlyNotReady && c.pluginServes(name) {
			return every, noneToRestart(every)
		}
		return every, c.restartPlugin(name)
	}
	defer t.End()
	down, up := c.byPlugin(name, c.otherReplicas(&every), &every)
	selfUp := c.pluginServes(name)
	if onlyNotReady {
		if up = nil; selfUp && len(down) == 0 {
			return every, noneToRestart(every)
		}
	}
	halted := ""
	if selfUp {
		halted = c.askOthers(t, &every, store.CommandRestart, down, "")
	}
	switch {
	case onlyNotReady && selfUp:
	case halted != "":
		c.noteSelf(&every, did{ReplicaResult: server.ReplicaResult{State: server.ReplicaSkipped, Message: halted}})
	default:
		release := t.Hold()
		self, err := c.restartSelf(name)
		release()
		if err != nil && len(every.Replicas) == 0 {
			return server.EveryReplica{}, err
		}
		halted = c.noteSelf(&every, self)
	}
	if !selfUp {
		halted = c.askOthers(t, &every, store.CommandRestart, down, halted)
	}
	c.askOthers(t, &every, store.CommandRestart, up, halted)
	return every, nil
}

// noneToRestart is why a restart of the replicas that are not ready did none.
func noneToRestart(every server.EveryReplica) error {
	if every.ReplicasError != "" {
		return server.ErrOthersUnknown
	}
	return server.ErrAllReady
}

// pluginServes says whether this replica's plugin name takes requests.
func (c *Core) pluginServes(name string) bool {
	c.mu.Lock()
	reg := c.reg
	c.mu.Unlock()
	st := reg.Status(name)
	return st == registry.StatusReady || st == registry.StatusDegraded
}

// byPlugin splits others by whether their plugin name takes requests, as each
// last shared.
func (c *Core) byPlugin(name string, others []store.Replica, every *server.EveryReplica) (down, up []store.Replica) {
	if len(others) == 0 {
		return nil, nil
	}
	all, _, err := c.replicas.Reports()
	if err != nil {
		c.logger.Error("the other replicas of core are not asked", "error", err)
		every.ReplicasError = othersNotAsked
		return nil, nil
	}
	reports := map[string][]byte{}
	for _, r := range all {
		reports[r.ID] = r.Report
	}
	for _, o := range others {
		if server.NotReadyIn(reports[o.ID], name) {
			down = append(down, o)
		} else {
			up = append(up, o)
		}
	}
	return down, up
}

// beginEveryReplica waits for the turn to have every replica do something. It is
// nil without a database, and while that is away: then every says that the
// others are not asked.
func (c *Core) beginEveryReplica(ctx context.Context, kind store.CommandKind, plugin, by string) (*store.Turn, server.EveryReplica, error) {
	var every server.EveryReplica
	if c.commands == nil {
		return nil, every, nil
	}
	wait, cancel := context.WithTimeout(ctx, turnWait)
	defer cancel()
	for {
		t, err := c.commands.Begin(kind, plugin, by)
		var busy *store.BusyError
		switch {
		case err == nil:
			every.Command = t.ID
			return t, every, nil
		case !errors.As(err, &busy):
			c.logger.Error("the other replicas of core are not asked", "kind", string(kind), "plugin", plugin, "error", err)
			every.ReplicasError = othersNotAsked
			return nil, every, nil
		}
		on := busy.Command.AskedOn
		if kind == store.CommandRestart && busy.Command.Kind == kind && busy.Command.Plugin == plugin {
			return nil, every, &server.BusyError{Message: "plugin " + plugin + " is restarting on every replica of core already, as " + on + " was asked"}
		}
		if c.commands.Wait(wait) != nil {
			what := "a reload"
			if busy.Command.Kind == store.CommandRestart {
				what = "a restart of plugin " + busy.Command.Plugin
			}
			return nil, every, &server.BusyError{Message: what + " that " + on + " was asked for is still under way; try again when it is done"}
		}
	}
}

// otherReplicas are those to ask.
func (c *Core) otherReplicas(every *server.EveryReplica) []store.Replica {
	others, err := c.replicas.Others()
	if err != nil {
		c.logger.Error("the other replicas of core are not asked", "error", err)
		every.ReplicasError = othersNotAsked
	}
	return others
}

// noteSelf adds how this replica did to every, and answers why the replicas
// after it are not asked, if so.
func (c *Core) noteSelf(every *server.EveryReplica, self did) (halted string) {
	self.Name, self.Self = c.replicas.Name(), true
	every.Replicas = append(every.Replicas, self.ReplicaResult)
	if self.Halt {
		return haltedBy(self)
	}
	return ""
}

// askOthers has each of others do what t is for, one after the other, and
// adds how they did to every. None is asked when halted has a reason. It
// answers the reason for those after them.
func (c *Core) askOthers(t *store.Turn, every *server.EveryReplica, kind store.CommandKind, others []store.Replica, halted string) string {
	c.mu.Lock()
	mon := c.mon // whoever asked may be gone: only core stopping ends it
	c.mu.Unlock()
	for _, o := range others {
		d := did{ReplicaResult: server.ReplicaResult{State: server.ReplicaSkipped, Message: halted}}
		if halted == "" {
			d = c.askReplica(mon, t, o)
		}
		d.Name, d.Self = o.Name, false
		if halted == "" && d.Halt {
			halted = haltedBy(d)
		}
		c.commandResults.WithLabelValues(string(kind), d.State).Inc()
		if d.State != server.ReplicaDone {
			c.logger.Warn("another replica of core did not do what it was asked", "replica", d.Name, "kind", string(kind), "command", t.ID, "state", d.State, "reason", d.Message)
		}
		every.Replicas = append(every.Replicas, d.ReplicaResult)
	}
	return halted
}

func haltedBy(d did) string { return "not asked, because of " + d.Name + ": " + d.Message }

func (c *Core) askReplica(ctx context.Context, t *store.Turn, o store.Replica) did {
	if ctx.Err() != nil {
		return did{ReplicaResult: server.ReplicaResult{State: server.ReplicaSkipped, Message: "not asked, because " + c.replicas.Name() + " is stopping"}}
	}
	raw, err := t.Ask(ctx, o.ID)
	late := func(message string) did {
		// One that is still at it may be without its plugin now. Without
		// the database nobody else can be asked.
		return did{ReplicaResult: server.ReplicaResult{State: server.ReplicaTimeout, Message: message}, Halt: errors.Is(err, store.ErrNoAnswer) || errors.Is(err, store.ErrUnavailable)}
	}
	switch {
	case ctx.Err() != nil:
		return late(c.replicas.Name() + " stopped before the answer came")
	case errors.Is(err, store.ErrGone):
		return late("it stopped")
	case errors.Is(err, store.ErrNotTaken):
		return late("it timed out, and will not do it later")
	case errors.Is(err, store.ErrNoAnswer):
		return late("it began, but timed out")
	case errors.Is(err, store.ErrTurnLost):
		return did{ReplicaResult: server.ReplicaResult{State: server.ReplicaSkipped, Message: "not asked, because the database was unavailable for too long"}, Halt: true}
	case err != nil:
		return late("the database became unavailable, so its result is unknown")
	}
	var d did
	if json.Unmarshal(raw, &d) != nil || !slices.Contains(server.ReplicaStates, d.State) {
		return late("its result was lost while the database was unavailable")
	}
	return d
}

// reloadSelf reloads this replica and waits for the plugins that restarted.
func (c *Core) reloadSelf(ctx context.Context) (did, *server.Reload, error) {
	res, err := c.Reload(ctx)
	var bad *server.RejectedConfig
	switch {
	case errors.As(err, &bad):
		return did{ReplicaResult: server.ReplicaResult{State: server.ReplicaRejected, Message: "its kigumi.yml has problems, so it goes on with the last one", Problems: bad.Problems}, reason: "invalid_config"}, nil, err
	case err != nil:
		return failed("%v", err), nil, err
	}
	d := did{ReplicaResult: server.ReplicaResult{State: server.ReplicaDone, Changes: &res.Changes}}
	if why := c.waitReady(res.Restarted, nil); why != "" {
		d.State, d.Message, d.Halt, d.reason = server.ReplicaFailed, why, true, "not_ready"
	}
	return d, res, nil
}

// restartSelf restarts a plugin of this replica and waits until it is ready.
func (c *Core) restartSelf(name string) (did, error) {
	before := map[string]int{}
	c.mu.Lock()
	reg := c.reg
	c.mu.Unlock()
	for _, d := range reg.Details() {
		before[d.Name] = d.Restarts
	}
	if err := c.restartPlugin(name); err != nil {
		d := failed("plugin %s: %v", name, err)
		if errors.Is(err, server.ErrNotManaged) {
			d.Message = "it does not run plugin " + name
		} else {
			d.Halt = true // it is down here
		}
		return d, err
	}
	d := did{ReplicaResult: server.ReplicaResult{State: server.ReplicaDone}}
	if why := c.waitReady([]string{name}, before); why != "" {
		d.State, d.Message, d.Halt, d.reason = server.ReplicaFailed, why, true, "not_ready"
	}
	return d, nil
}

// waitReady waits until plugins, which restart, can take requests, each
// with more restarts than before when that is given. It answers why one can
// not.
func (c *Core) waitReady(plugins []string, before map[string]int) string {
	c.mu.Lock()
	reg, mon := c.reg, c.mon
	c.mu.Unlock()
	for end := time.Now().Add(c.readyTimeout); ; {
		why := ""
		for _, d := range reg.Details() {
			if !slices.Contains(plugins, d.Name) {
				continue
			}
			was, counted := before[d.Name]
			up := d.Status == registry.StatusReady || d.Status == registry.StatusDegraded
			if !up || counted && d.Restarts <= was {
				why = fmt.Sprintf("plugin %s is not ready %v after its restart", d.Name, c.readyTimeout)
			}
		}
		if why == "" || time.Now().After(end) {
			return why
		}
		select {
		case <-mon.Done():
			return "it is stopping"
		case <-time.After(min(c.monitorInterval, 200*time.Millisecond)):
		}
	}
}

// takeCommands has this replica do what others ask of it, until ctx ends.
func (c *Core) takeCommands(ctx context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.commands == nil || c.stopped {
		return
	}
	c.loops.Go(func() {
		c.commands.Run(ctx, func(ctx context.Context, cmd store.Command) any { return c.doCommand(ctx, cmd) })
	})
}

// doCommand does what another replica asked: one of two things, with this
// replica's own kigumi.yml and plugins. Whoever asked was allowed to there.
func (c *Core) doCommand(ctx context.Context, cmd store.Command) did {
	c.logger.Info("another replica of core was asked, so this one does it too", "audit", true, "kind", string(cmd.Kind), "plugin", cmd.Plugin, "by", cmd.AskedBy, "replica", cmd.AskedOn, "command", cmd.ID)
	if al := c.auditLog(); al != nil && c.conf().Audit.OnFailure == config.AuditRefuse {
		if err := al.Ready(); err != nil {
			c.logger.Error("audit log cannot take events", "error", err, "refused", true)
			return failed("its audit trail can't take the event, so it did nothing")
		}
	}
	var d did
	switch cmd.Kind {
	case store.CommandReload:
		if c.load == nil {
			d = failed("it has no config file to reload")
			break
		}
		d, _, _ = c.reloadSelf(ctx)
	case store.CommandRestart:
		d, _ = c.restartSelf(cmd.Plugin)
	default:
		return failed("its version of kigumi can't do this")
	}
	c.auditCommand(cmd, d)
	return d
}

func (c *Core) auditLog() *audit.Log {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.audit
}

// auditCommand records what this replica did. Core acted: who asked is what
// the other replica wrote, whose own event, with the same correlationId, has
// the proof.
func (c *Core) auditCommand(cmd store.Command, d did) {
	al := c.auditLog()
	if al == nil {
		return
	}
	rec := audit.Record{Type: "core.config.reload", Outcome: "success", Actor: specaudit.Actor{Type: "system", Sub: "core"}, CorrelationID: cmd.ID,
		Data: map[string]any{"askedBy": cmd.AskedBy, "askedOn": cmd.AskedOn}}
	if cmd.Kind == store.CommandRestart {
		rec.Type, rec.Resource = "core.plugin.restart", &specaudit.Resource{Type: "plugin", Name: cmd.Plugin}
	}
	if d.State != server.ReplicaDone {
		rec.Outcome, rec.Reason = "failure", d.reason
	}
	if err := al.Write(context.Background(), rec); err != nil {
		c.logger.Error("audit event not recorded", "type", rec.Type, "by", cmd.AskedBy, "error", err)
	}
}
