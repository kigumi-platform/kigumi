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
	"kigumi.sadman.xyz/kigumi/internal/plugin"
	"kigumi.sadman.xyz/kigumi/internal/server"
)

// databaseSetupTimeout bounds making one plugin's schema and login.
const databaseSetupTimeout = 30 * time.Second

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
	mu   sync.Mutex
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
	s := &c.database
	s.mu.Lock() // one at a time; a waiting plugin's is quick once the first connected
	defer s.mu.Unlock()
	if s.done[ref.Name] {
		return d, nil
	}
	ctx, cancel := context.WithTimeout(ctx, databaseSetupTimeout)
	defer cancel()
	err = func() error {
		admin, err := readURLFile(conf.Database.AdminURLFile)
		if err != nil {
			return fmt.Errorf("database.adminUrlFile: %w", err)
		}
		a, err := database.New(conf.Database.URL, conf.Database.RolePrefix, conf.Database.KeyFile)
		if err != nil {
			return err
		}
		ch, err := a.Setup(ctx, admin, []string{ref.Name}, database.SetupOptions{})
		if err == nil && len(ch[0].Created) > 0 {
			c.logger.Info("set up a plugin's place in the database", "plugin", ref.Name, "schema", ch[0].Schema, "login", ch[0].Login, "created", ch[0].Created)
		}
		return err
	}()
	if s.done == nil {
		s.done, s.errs = map[string]bool{}, map[string]error{}
	}
	if err != nil {
		c.logger.Error("cannot set up a plugin's place in the database", "plugin", ref.Name, "error", err)
		s.errs[ref.Name] = err
		return d, nil
	}
	s.done[ref.Name] = true
	delete(s.errs, ref.Name)
	return d, nil
}

// databaseCondition is DatabaseSetUp: whether core could make every
// plugin's schema and login; none when that is not core's to do.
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
