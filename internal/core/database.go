package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/database"
	"kigumi.sadman.xyz/kigumi/internal/naming"
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/server"
	"kigumi.sadman.xyz/kigumi/internal/store"
)

// databaseSetupTimeout bounds making one plugin's schema and login.
const databaseSetupTimeout = 30 * time.Second

// databaseSetupAgain is how often core tries again what failed.
var databaseSetupAgain = 5 * time.Second

// PluginDatabase is where the plugin ref keeps its records: nil for its
// own SQLite file.
func PluginDatabase(c *config.Config, ref config.PluginRef) (*server.PluginDatabase, error) {
	d, own := c.Database, ref.Database
	out := &server.PluginDatabase{Migrate: config.DatabaseMigrateAuto}
	if d != nil {
		out.Migrate, out.MaxConnections = d.Migrate, d.MaxConnections
	}
	if own != nil && own.MaxConnections > 0 {
		out.MaxConnections = own.MaxConnections
	}
	switch {
	case own != nil && own.URLFile != "":
		u, err := readURLFile(own.URLFile)
		if err != nil {
			return nil, fmt.Errorf("plugins[].database.urlFile of %s: %w", ref.Name, err)
		}
		out.URL = u
	case d != nil:
		a, err := database.New(d.URL, d.RolePrefix, d.KeyFile)
		if err != nil {
			return nil, err
		}
		out.URL = a.URL(ref.Name)
	default:
		return nil, nil
	}
	return out, nil
}

func readURLFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	u := strings.TrimSpace(string(b))
	if u == "" {
		return "", fmt.Errorf("%s is empty", path)
	}
	return u, nil
}

// DatabaseEnv is what a managed plugin's environment says of d.
func DatabaseEnv(d *server.PluginDatabase) map[string]string {
	if d == nil {
		return nil
	}
	env := map[string]string{"KIGUMI_DATABASE_URL": d.URL, "KIGUMI_DATABASE_MIGRATE": d.Migrate}
	if d.MaxConnections > 0 {
		env["KIGUMI_DATABASE_MAX_CONNECTIONS"] = strconv.Itoa(d.MaxConnections)
	}
	return env
}

// keepsRecords says whether ref's manifest file says it uses a database;
// one that says nothing of itself yet may.
func keepsRecords(ref config.PluginRef) bool {
	m := fileManifest(ref)
	return m == nil || m.Database
}

// databaseSetup is what core last knew of making plugins' schemas.
type databaseSetup struct {
	turn sync.Mutex      // one plugin at a time: a waiting one's is quick once the first connected
	mu   sync.Mutex      // of the maps
	done map[string]bool // plugins with a schema and login
	errs map[string]error
}

// databaseFor is where ref keeps its records, its schema and login made
// when core may (database.adminUrlFile). Failing to make them does not
// keep the plugin from starting: they may be there already, and it says
// so itself when they are not.
func (c *Core) databaseFor(ctx context.Context, ref config.PluginRef) (*server.PluginDatabase, error) {
	conf := c.conf()
	d, err := PluginDatabase(conf, ref)
	if err != nil || d == nil || ref.Database != nil && ref.Database.URLFile != "" || conf.Database.AdminURLFile == "" {
		return d, err
	}
	_ = c.setUpDatabase(ctx, ref.Name)
	return d, nil
}

// setUpDatabase makes the schema and login of name, a plugin or core
// itself, with database.adminUrlFile, unless it did before.
func (c *Core) setUpDatabase(ctx context.Context, name string) error {
	conf := c.conf()
	s := &c.database
	s.turn.Lock()
	defer s.turn.Unlock()
	s.mu.Lock()
	done := s.done[name]
	s.mu.Unlock()
	if done {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, databaseSetupTimeout)
	defer cancel()
	err := func() error {
		admin, err := readURLFile(conf.Database.AdminURLFile)
		if err != nil {
			return fmt.Errorf("database.adminUrlFile: %w", err)
		}
		a, err := database.New(conf.Database.URL, conf.Database.RolePrefix, conf.Database.KeyFile)
		if err != nil {
			return err
		}
		ch, err := a.Setup(ctx, admin, []string{name}, database.SetupOptions{})
		if err == nil && len(ch[0].Created) > 0 {
			c.logger.Info("set up a place in the database", "plugin", name, "schema", ch[0].Schema, "login", ch[0].Login, "created", ch[0].Created)
		}
		return err
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done == nil {
		s.done, s.errs = map[string]bool{}, map[string]error{}
	}
	if err != nil {
		if old := s.errs[name]; old == nil || old.Error() != err.Error() {
			c.logger.Error("cannot set up a place in the database", "plugin", name, "error", err)
		}
		s.errs[name] = err
		return err
	}
	s.done[name] = true
	delete(s.errs, name)
	return nil
}

// retrySetUps tries again what setUpDatabase failed at, until ctx ends: a
// plugin whose schema and login are there already may never ask again.
func (c *Core) retrySetUps(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(databaseSetupAgain):
		}
		wanted := map[string]bool{naming.ReservedPluginName: true}
		for _, ref := range c.conf().Plugins {
			wanted[ref.Name] = true
		}
		var failed []string
		c.database.mu.Lock()
		for name := range c.database.errs {
			if wanted[name] {
				failed = append(failed, name)
			} else {
				delete(c.database.errs, name)
			}
		}
		c.database.mu.Unlock()
		for _, name := range failed {
			if c.setUpDatabase(ctx, name) != nil {
				break // the others fail the same way
			}
		}
	}
}

// openStore is core's own place in the database, nil without a database
// setting. It connects in the background: core starts without it, and takes
// traffic once it was there.
func (c *Core) openStore() (*store.DB, *store.Replicas, error) {
	d := c.conf().Database
	if d == nil {
		return nil, nil, nil
	}
	a, err := database.New(d.URL, d.RolePrefix, d.KeyFile)
	if err != nil {
		return nil, nil, err
	}
	o := store.Options{URL: a.URL(naming.ReservedPluginName), Manual: d.Migrate == config.DatabaseMigrateManual, MaxConns: d.MaxConnections, Logger: c.logger}
	if d.AdminURLFile != "" {
		o.Setup = func(ctx context.Context) error { return c.setUpDatabase(ctx, naming.ReservedPluginName) }
	}
	db, err := store.New(o)
	if err != nil {
		return nil, nil, err
	}
	name, err := AuditInstance(c.conf().Audit)
	if err != nil {
		return nil, nil, err
	}
	self := store.Replica{Name: name, Version: c.version, KeyID: c.signer.KeyID(), PublicKey: c.signer.PublicKey()}
	replicas := store.Join(db, self, func() string { return c.conf().SharedHash })
	c.signer.SetPeers(replicas)
	return db, replicas, nil
}

// storeWait is how long core waits for its database before it starts the
// plugins without it.
const storeWait = 5 * time.Second

// runStore keeps db, replicas, limits, events and setUps until the function it answers
// is called.
func runStore(db *store.DB, replicas *store.Replicas, limits *server.LimitSync, events *server.EventHub, setUps func(context.Context)) (stop func()) {
	said, stopSaying := context.WithCancel(context.Background())
	run, stopRun := context.WithCancel(context.Background())
	var saying, running sync.WaitGroup
	saying.Go(func() { replicas.Run(said) })
	saying.Go(func() { limits.Run(said) })
	saying.Go(func() { events.Run(said) })
	running.Go(func() { db.Run(run) })
	running.Go(func() { setUps(run) })
	return func() {
		stopSaying() // says that it stopped, with the database still open
		saying.Wait()
		stopRun()
		running.Wait()
	}
}

// storeCondition is DatabaseReady: whether core can use its own place in
// the database; none without one.
func (c *Core) storeCondition() []plugin.Condition {
	c.mu.Lock()
	db := c.store
	c.mu.Unlock()
	if db == nil {
		return nil
	}
	cond := plugin.Condition{Type: "DatabaseReady", Status: "True", Reason: "Ready"}
	if err := db.Err(); err != nil {
		cond.Status, cond.Reason, cond.Severity, cond.Message = "False", "Unavailable", plugin.SeverityError, err.Error()
		var pending *store.PendingError
		if errors.As(err, &pending) {
			cond.Reason = "SchemaPending"
		}
	}
	return []plugin.Condition{cond}
}

// databaseCondition is DatabaseSetUp: whether core could make every
// schema and login, its own too; none when that is not core's to do.
func (c *Core) databaseCondition() []plugin.Condition {
	if d := c.conf().Database; d == nil || d.AdminURLFile == "" {
		return nil
	}
	c.database.mu.Lock()
	defer c.database.mu.Unlock()
	cond := plugin.Condition{Type: "DatabaseSetUp", Status: "True", Reason: "SetUp"}
	var errs []error
	for name, err := range c.database.errs {
		errs = append(errs, fmt.Errorf("%s: %w", name, err))
	}
	if len(errs) > 0 {
		cond.Status, cond.Reason, cond.Message = "False", "SetupFailed", errors.Join(errs...).Error()
	}
	return []plugin.Condition{cond}
}

// externalDatabase answers a plugin that runs elsewhere where its records
// are (GET /_kigumi/database).
func (c *Core) externalDatabase(ctx context.Context, name string) (*server.PluginDatabase, error) {
	for _, ref := range c.conf().Plugins {
		if ref.Name == name {
			return c.databaseFor(ctx, ref)
		}
	}
	return nil, nil
}
