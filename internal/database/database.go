// Package database gives each plugin that keeps records its own place in
// the PostgreSQL database of kigumi.yml's database setting: a schema only
// it can use, and a login whose password is derived from one key, so
// nothing per plugin is stored and every replica of core knows it.
//
// The schema belongs to a role that cannot sign in, <prefix><plugin>. The
// login is <prefix><plugin>_<key id>, which acts as that role. A new key
// so makes new logins beside the old ones, and running plugins keep theirs
// until they restart.
package database

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// MinKey is the fewest bytes a key has.
	MinKey = 32
	// MinVersion is the oldest PostgreSQL, as server_version_num.
	MinVersion = 150000

	maxName = 63 // PostgreSQL cuts longer names short
	keyIDs  = 8
)

// Access makes the plugins' logins.
type Access struct {
	url    *url.URL
	prefix string
	key    []byte
}

// CheckURL says what is wrong with raw as database.url, or "".
func CheckURL(raw string) string {
	u, err := url.Parse(raw)
	switch {
	case err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql"):
		return "must be a PostgreSQL URL, such as postgres://db.example.com:5432/kigumi"
	case u.User != nil:
		return "must have no user or password: each plugin gets a login of its own"
	case u.Host == "" && u.Query().Get("host") == "":
		return "must name a host"
	case strings.Trim(u.Path, "/") == "":
		return "must name a database, such as postgres://db.example.com:5432/kigumi"
	}
	return ""
}

// New is the access to the database at raw with the key in keyFile.
func New(raw, prefix, keyFile string) (*Access, error) {
	if p := CheckURL(raw); p != "" {
		return nil, errors.New("database.url " + p)
	}
	u, _ := url.Parse(raw)
	b, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("database.keyFile: %w", err)
	}
	key := []byte(strings.TrimSpace(string(b)))
	if len(key) < MinKey {
		return nil, fmt.Errorf("database.keyFile: %s has %d characters, want at least %d, such as from openssl rand -base64 48", keyFile, len(key), MinKey)
	}
	return &Access{url: secured(u), prefix: prefix, key: key}, nil
}

// secured is u with the server's certificate checked, unless u says
// otherwise or the server is on this machine.
func secured(u *url.URL) *url.URL {
	c := *u
	q := c.Query()
	h := c.Hostname()
	ip := net.ParseIP(h)
	local := h == "" || h == "localhost" || ip != nil && ip.IsLoopback()
	if !q.Has("sslmode") && !local {
		q.Set("sslmode", "verify-full")
		c.RawQuery = q.Encode()
	}
	return &c
}

// Unverified says whether the connection to raw may be read or taken over
// on the way: a remote server with its certificate not checked.
func Unverified(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	m := secured(u).Query().Get("sslmode")
	return m != "" && m != "verify-full" && secured(&url.URL{Host: u.Host}).RawQuery != ""
}

func (a *Access) mac(what string) []byte {
	h := hmac.New(sha256.New, a.key)
	h.Write([]byte("kigumi-database/" + what))
	return h.Sum(nil)
}

// KeyID names the key; it does not give it away.
func (a *Access) KeyID() string { return hex.EncodeToString(a.mac("id"))[:keyIDs] }

// Role is the role and the schema of plugin's records.
func (a *Access) Role(plugin string) string {
	n := a.prefix + strings.ReplaceAll(plugin, "-", "_")
	if room := maxName - 1 - keyIDs; len(n) > room {
		h := sha256.Sum256([]byte(n))
		n = n[:room-9] + "_" + hex.EncodeToString(h[:4])
	}
	return n
}

// login is the name plugin signs in with.
func (a *Access) login(plugin string) string { return a.Role(plugin) + "_" + a.KeyID() }

func (a *Access) password(plugin string) string {
	return base64.RawURLEncoding.EncodeToString(a.mac("password/" + a.Role(plugin)))
}

// URL is plugin's connection, its password included.
func (a *Access) URL(plugin string) string {
	u := *a.url
	u.User = url.UserPassword(a.login(plugin), a.password(plugin))
	return u.String()
}

// Change is what Setup did for a plugin.
type Change struct {
	Plugin  string   `json:"plugin"`
	Schema  string   `json:"schema"`
	Login   string   `json:"login"`
	Created []string `json:"created,omitempty"` // role, schema, login
	Removed []string `json:"removed,omitempty"` // logins of keys no longer used
}

// admin is how to connect at adminURL, with the server checked as for the
// others: as it says itself, else as database.url does, else as secured has
// it.
func (a *Access) admin(adminURL string) (*pgx.ConnConfig, error) {
	bad := errors.New("the database admin URL is not a PostgreSQL URL") // the parser's error may show it
	u, err := url.Parse(adminURL)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return nil, bad
	}
	cfg, err := pgx.ParseConfig(adminURL)
	if err != nil {
		return nil, bad
	}
	if q := u.Query(); !q.Has("sslmode") && !strings.HasPrefix(cfg.Host, "/") { // else a socket
		mode := a.url.Query().Get("sslmode")
		if mode == "" {
			mode = secured(&url.URL{Host: net.JoinHostPort(cfg.Host, "1")}).Query().Get("sslmode")
		}
		if ca := a.url.Query().Get("sslrootcert"); ca != "" && !q.Has("sslrootcert") {
			q.Set("sslrootcert", ca)
		}
		if mode != "" {
			q.Set("sslmode", mode)
		}
		u.RawQuery = q.Encode()
		if cfg, err = pgx.ParseConfig(u.String()); err != nil {
			return nil, fmt.Errorf("database.url: sslmode or sslrootcert: %w", errors.Unwrap(err))
		}
	}
	if cfg.ConnectTimeout == 0 {
		cfg.ConnectTimeout = 10 * time.Second
	}
	return cfg, nil
}

// SetupOptions change what Setup does.
type SetupOptions struct {
	// RemoveOldLogins drops the logins of other keys, once no plugin uses them.
	RemoveOldLogins bool
	// DryRun changes nothing, and answers what it would.
	DryRun bool
}

// Setup makes what the plugins lack: role, schema and login. adminURL
// signs in a user with CREATEROLE, and CREATE on the database. It is one
// transaction, and one core at a time does it.
func (a *Access) Setup(ctx context.Context, adminURL string, plugins []string, o SetupOptions) ([]Change, error) {
	cfg, err := a.admin(adminURL)
	if err != nil {
		return nil, err
	}
	c, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		var pg *pgconn.PgError
		if errors.As(err, &pg) {
			return nil, fmt.Errorf("signing in to the database as its admin: %s", pg.Message)
		}
		return nil, fmt.Errorf("can't connect to the database at %s:%d as its admin: %s", cfg.Host, cfg.Port, Reason(err))
	}
	defer c.Close(context.WithoutCancel(ctx))
	var version int
	var name string
	if err := c.QueryRow(ctx, `SELECT current_setting('server_version_num')::int, current_database()`).Scan(&version, &name); err != nil {
		return nil, err
	}
	if version < MinVersion {
		return nil, fmt.Errorf("PostgreSQL %d is too old: kigumi needs %d or later", version/10000, MinVersion/10000)
	}
	if want := strings.Trim(a.url.Path, "/"); name != want {
		return nil, fmt.Errorf("the admin URL is of the database %s, but database.url names %s", name, want)
	}
	tx, err := c.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('kigumi-database-setup', 0))`); err != nil {
		return nil, err
	}
	var out []Change
	for _, p := range slices.Sorted(slices.Values(plugins)) {
		ch, err := a.setup(ctx, tx, p, o)
		if err != nil {
			return nil, fmt.Errorf("plugin %s: %w", p, err)
		}
		out = append(out, ch)
	}
	if o.DryRun {
		return out, nil
	}
	return out, tx.Commit(ctx)
}

func (a *Access) setup(ctx context.Context, tx pgx.Tx, plugin string, o SetupOptions) (Change, error) {
	role, login := a.Role(plugin), a.login(plugin)
	ch := Change{Plugin: plugin, Schema: role, Login: login}
	id := func(n string) string { return pgx.Identifier{n}.Sanitize() }
	exec := func(what string, qs ...string) error {
		for _, q := range qs {
			if _, err := tx.Exec(ctx, q); err != nil {
				var pg *pgconn.PgError
				if errors.As(err, &pg) && pg.Code == "42501" {
					return fmt.Errorf("the admin user may not make the %s: %s; it needs CREATEROLE, and CREATE on the database", what, pg.Message)
				}
				return fmt.Errorf("making the %s: %w", what, err)
			}
		}
		ch.Created = append(ch.Created, what)
		return nil
	}
	has := func(q, name string) (ok bool, err error) {
		err = tx.QueryRow(ctx, `SELECT EXISTS (`+q+`)`, name).Scan(&ok)
		return ok, err
	}
	ok, err := has(`SELECT FROM pg_roles WHERE rolname = $1`, role)
	if err == nil && !ok {
		err = exec("role", `CREATE ROLE `+id(role)+` NOLOGIN`, `GRANT `+id(role)+` TO CURRENT_USER`)
	}
	if err != nil {
		return ch, err
	}
	var owner string
	err = tx.QueryRow(ctx, `SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = $1`, role).Scan(&owner)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		err = exec("schema", `CREATE SCHEMA `+id(role)+` AUTHORIZATION `+id(role))
	case err == nil && owner != role:
		err = fmt.Errorf("the schema %s belongs to %s, not to kigumi: set database.rolePrefix to another prefix", role, owner)
	}
	if err != nil {
		return ch, err
	}
	if ok, err = has(`SELECT FROM pg_roles WHERE rolname = $1`, login); err == nil && !ok {
		var hash string
		if hash, err = verifier(a.password(plugin)); err != nil {
			return ch, err
		}
		l := `ALTER ROLE ` + id(login) + ` SET `
		err = exec("login",
			// the hash, not the password, which the server's log may show
			`CREATE ROLE `+id(login)+` LOGIN PASSWORD '`+hash+`' IN ROLE `+id(role),
			l+`role = '`+role+`'`,
			l+`search_path = '`+role+`'`,
			l+`statement_timeout = '30s'`,
			l+`lock_timeout = '10s'`,
			l+`idle_in_transaction_session_timeout = '60s'`)
	}
	if err != nil || !o.RemoveOldLogins {
		return ch, err
	}
	rows, err := tx.Query(ctx, `SELECT rolname FROM pg_roles WHERE rolcanlogin AND rolname <> $1 AND rolname ~ $2`, login, `^`+role+`_[0-9a-f]{8}$`)
	if err != nil {
		return ch, err
	}
	old, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return ch, err
	}
	for _, l := range old {
		if _, err := tx.Exec(ctx, `DROP ROLE `+id(l)); err != nil {
			return ch, fmt.Errorf("removing the login %s: %w", l, err)
		}
		ch.Removed = append(ch.Removed, l)
	}
	return ch, nil
}

// verifier is the SCRAM-SHA-256 hash PostgreSQL keeps of password.
func verifier(password string) (string, error) {
	const n = 4096
	salt := make([]byte, 16)
	rand.Read(salt)
	salted, err := pbkdf2.Key(sha256.New, password, salt, n, sha256.Size)
	if err != nil {
		return "", err
	}
	mac := func(s string) []byte {
		h := hmac.New(sha256.New, salted)
		h.Write([]byte(s))
		return h.Sum(nil)
	}
	stored := sha256.Sum256(mac("Client Key"))
	b := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", n, b(salt), b(stored[:]), b(mac("Server Key"))), nil
}
