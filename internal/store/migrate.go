package store

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The schema's steps, in the order of their numbers. Once released, a step
// never changes. The version before goes on using the schema while a
// rolling upgrade replaces it, so a step only adds; one that cannot is named
// .breaking.sql, and older versions then refuse the database.
//
//go:embed migrations/*.sql
var files embed.FS

var fileRE = regexp.MustCompile(`^([0-9]{4})-([a-z0-9-]+?)(\.breaking)?\.sql$`)

type migration struct {
	version   int
	name, sql string
	breaking  bool
}

func (m migration) checksum() string {
	h := sha256.Sum256([]byte(m.sql))
	return hex.EncodeToString(h[:])
}

var migrations = mustLoad()

func mustLoad() []migration {
	list, err := files.ReadDir("migrations")
	if err != nil {
		panic(err)
	}
	var out []migration
	for i, f := range list {
		m := fileRE.FindStringSubmatch(f.Name())
		if m == nil {
			panic("store: " + f.Name() + ": a migration is named as 0001-init.sql")
		}
		v, _ := strconv.Atoi(m[1])
		if v != i+1 {
			panic("store: " + f.Name() + ": migrations count from 1 without gaps")
		}
		b, err := files.ReadFile("migrations/" + f.Name())
		if err != nil {
			panic(err)
		}
		out = append(out, migration{version: v, name: m[2], sql: string(b), breaking: m[3] != ""})
	}
	return out
}

// PendingError is a schema that waits for kigumi db migrate.
type PendingError struct{ Pending int }

func (e *PendingError) Error() string {
	return fmt.Sprintf("core's database needs %d schema change(s): run kigumi db migrate", e.Pending)
}
func (e *PendingError) Is(err error) bool { return err == ErrUnavailable }

// SchemaError is a schema this version of core cannot use. Waiting does not
// help, but another version or a restored database does, so calls fail as
// if the database were away.
type SchemaError struct{ msg string }

func (e *SchemaError) Error() string     { return e.msg }
func (e *SchemaError) Is(err error) bool { return err == ErrUnavailable }

// Version is the schema's version and the latest this core has. It is 0 for
// a new database.
func Version(ctx context.Context, c Conn) (have, latest int, err error) {
	have, err = version(ctx, c)
	return have, len(migrations), err
}

// version checks what ran against the steps this core has.
func version(ctx context.Context, c Conn) (int, error) {
	var schema *string
	var made bool
	err := c.QueryRow(ctx, `SELECT current_schema(), EXISTS (SELECT FROM information_schema.tables WHERE table_schema = current_schema() AND table_name = 'kigumi_migrations')`).Scan(&schema, &made)
	switch {
	case err != nil:
		return 0, err
	case schema == nil:
		return 0, &unavailable{err: errors.New("core has no schema in it: run kigumi db setup")}
	case !made:
		return 0, nil
	}
	rows, err := c.Query(ctx, `SELECT version, name, checksum, breaking FROM kigumi_migrations ORDER BY version`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var v int
		var name, sum string
		var breaking bool
		if err := rows.Scan(&v, &name, &sum, &breaking); err != nil {
			return 0, err
		}
		if n++; v != n {
			return 0, &SchemaError{fmt.Sprintf("core's list of schema changes has no number %d: restore the database from a backup", n)}
		}
		if n > len(migrations) {
			if breaking {
				return 0, &SchemaError{fmt.Sprintf("a newer kigumi changed the database, %d (%s), in a way this one can't use: run the newer version, or restore a backup from before", v, name)}
			}
			continue
		}
		if m := migrations[n-1]; m.checksum() != sum {
			return 0, &SchemaError{fmt.Sprintf("schema change %d (%s) in the database is not the one this kigumi has (%s)", v, name, m.name)}
		}
	}
	return n, rows.Err()
}

// Migrate runs the steps the database lacks and answers how many it ran,
// each in a transaction that waits for other replicas'. With run false, steps
// that are missing are a PendingError.
func Migrate(ctx context.Context, pool *pgxpool.Pool, run bool) (int, error) {
	for ran := 0; ; {
		have, err := version(ctx, pool)
		if err != nil {
			return ran, err
		}
		if have >= len(migrations) {
			return ran, nil
		}
		if !run {
			return ran, &PendingError{Pending: len(migrations) - have}
		}
		did, err := step(ctx, pool, migrations[have])
		if err != nil {
			return ran, fmt.Errorf("schema change %d (%s): %w", migrations[have].version, migrations[have].name, err)
		}
		if did {
			ran++
		}
	}
}

func step(ctx context.Context, pool *pgxpool.Pool, m migration) (did bool, err error) {
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for _, q := range []string{
			`SET LOCAL statement_timeout = 0`, `SET LOCAL lock_timeout = '30s'`,
			`SELECT pg_advisory_xact_lock(hashtextextended('kigumi-store-migrate:' || current_schema(), 0))`,
			`CREATE TABLE IF NOT EXISTS kigumi_migrations (
				version  integer PRIMARY KEY,
				name     text NOT NULL,
				checksum text NOT NULL,
				breaking boolean NOT NULL,
				applied  timestamptz NOT NULL DEFAULT now()
			)`,
		} {
			if _, err := tx.Exec(ctx, q); err != nil {
				return err
			}
		}
		var last int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM kigumi_migrations`).Scan(&last); err != nil {
			return err
		}
		if last != m.version-1 {
			return nil // another replica ran it while this one waited
		}
		if _, err := tx.Exec(ctx, m.sql); err != nil { // no arguments: several statements in one go
			return err
		}
		did = true
		_, err := tx.Exec(ctx, `INSERT INTO kigumi_migrations (version, name, checksum, breaking) VALUES ($1, $2, $3, $4)`, m.version, m.name, m.checksum(), m.breaking)
		return err
	})
	return did && err == nil, err
}

// Open connects to url for a command, with no loop beside it. The caller
// closes the pool.
func Open(ctx context.Context, url string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		return nil, errors.New("the database URL is not a PostgreSQL URL")
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = connectTimeout
	}
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, connectTimeout+time.Second)
	defer cancel()
	if err := pool.Ping(pctx); err != nil {
		pool.Close()
		return nil, wrap(err)
	}
	return pool, nil
}

// PeopleVersion is the schema change that made the table of people.
const PeopleVersion = 2
