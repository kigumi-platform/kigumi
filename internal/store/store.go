// Package store is core's own place in the PostgreSQL database of
// kigumi.yml's database setting: what several replicas of core share, such as
// sessions and the public keys they sign with. Plugins cannot read it.
//
// The database may be away, when core starts or at any time later. Calls
// then fail at once with ErrUnavailable, and work again by themselves.
package store

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"kigumi.sadman.xyz/kigumi/internal/database"
)

const (
	connectTimeout = 5 * time.Second
	// callTimeout bounds one call: requests wait for it.
	callTimeout     = 3 * time.Second
	prepareTimeout  = 10 * time.Minute // another replica may be changing the schema
	retryEvery      = time.Second
	pingEvery       = 5 * time.Second
	defaultMaxConns = 10
	txTries         = 5
)

// ErrUnavailable is the database that cannot be used now: answer 503.
var ErrUnavailable = errors.New("the database is unavailable")

// Options are where the store is.
type Options struct {
	// URL is core's login (database.Access.URL).
	URL string
	// Manual leaves schema changes to kigumi db migrate.
	Manual bool
	// MaxConns is the most connections for calls, 10 by default. One more
	// waits for notes.
	MaxConns int
	// Setup, when set, makes core's schema and login. It runs before each
	// try to connect until it succeeds.
	Setup  func(context.Context) error
	Logger *slog.Logger
}

// DB is core's store. It is safe for concurrent use.
type DB struct {
	o    Options
	pool *pgxpool.Pool
	log  *slog.Logger

	notes notes

	mu     sync.Mutex
	err    error // why it cannot be used; nil when it can
	setUp  bool
	first  []func(context.Context, pgx.Tx) error
	ready  chan struct{} // closed once it was usable for the first time
	opened bool
	wake   chan struct{}
	stats  stats
}

// New is the store at o.URL. Nothing connects before Run.
func New(o Options) (*DB, error) {
	cfg, err := pgxpool.ParseConfig(o.URL)
	if err != nil {
		return nil, errors.New("the database URL is not a PostgreSQL URL") // err may show it
	}
	if cfg.ConnConfig.ConnectTimeout == 0 {
		cfg.ConnConfig.ConnectTimeout = connectTimeout
	}
	cfg.MaxConns = defaultMaxConns
	if o.MaxConns > 0 {
		cfg.MaxConns = int32(o.MaxConns)
	}
	cfg.MinConns = 0
	cfg.MaxConnIdleTime = 5 * time.Minute
	cfg.MaxConnLifetime = 30 * time.Minute // to follow a failover or a new password
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		return nil, errors.New("the database URL cannot be used")
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	return &DB{o: o, pool: pool, log: o.Logger, err: errNotYet, ready: make(chan struct{}), wake: make(chan struct{}, 1), stats: newStats()}, nil
}

var errNotYet = &unavailable{err: errors.New("not connected yet")}

// First has f run once, in a transaction, after the schema is up to date
// and before anyone can use the store. It is tried again until it succeeds.
// Call it before Run.
func (d *DB) First(f func(context.Context, pgx.Tx) error) { d.first = append(d.first, f) }

// Ready is closed once the store could be used for the first time.
func (d *DB) Ready() <-chan struct{} { return d.ready }

// Err is nil while the store can be used, else why not.
func (d *DB) Err() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

// Run connects, keeps the store usable and hands out notes until ctx ends,
// then closes it.
func (d *DB) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { d.listen(ctx) })
	for ctx.Err() == nil {
		wait := pingEvery
		if d.Err() != nil {
			d.setErr(ctx, d.prepare(ctx))
		} else {
			pctx, cancel := context.WithTimeout(ctx, callTimeout)
			d.setErr(ctx, wrap(d.pool.Ping(pctx)))
			cancel()
		}
		if d.Err() != nil {
			wait = retryEvery
		}
		select {
		case <-ctx.Done():
		case <-d.wake: // a call failed
			select {
			case <-ctx.Done():
			case <-time.After(retryEvery / 5):
			}
		case <-time.After(wait):
		}
	}
	wg.Wait()
	d.pool.Close()
}

// prepare connects and brings the schema up to date.
func (d *DB) prepare(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, prepareTimeout)
	defer cancel()
	if d.o.Setup != nil && !d.setUp {
		if err := d.o.Setup(ctx); err == nil {
			d.setUp = true
		}
		// A failure is the setup's to report. The schema may be there already.
	}
	pctx, pcancel := context.WithTimeout(ctx, connectTimeout)
	err := d.pool.Ping(pctx)
	pcancel()
	if err != nil {
		return wrap(err)
	}
	if _, err := Migrate(ctx, d.pool, !d.o.Manual); err != nil {
		return wrap(err)
	}
	if d.opened {
		return nil
	}
	for len(d.first) > 0 {
		if err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error { return d.first[0](ctx, tx) }); err != nil {
			return err
		}
		d.first = d.first[1:]
	}
	return nil
}

func (d *DB) setErr(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	if err = wrap(err); err != nil && !errors.Is(err, ErrUnavailable) {
		err = &unavailable{err: err} // whatever it is, nobody can use the store
	}
	d.mu.Lock()
	before := d.err
	d.err = err
	opened := err == nil && !d.opened
	if opened {
		d.opened = true
	}
	d.mu.Unlock()
	switch {
	case err != nil && (before == nil || before.Error() != err.Error()):
		d.log.Error("core's database cannot be used", "error", err)
	case err == nil && before != nil:
		d.log.Info("core's database can be used")
		d.notes.missed() // whatever was noted meanwhile
	}
	if opened {
		close(d.ready)
	}
}

// failed notes that a call found the database away, so the calls after it
// fail at once instead of each waiting for its own timeout.
func (d *DB) failed(err error) {
	d.mu.Lock()
	was := d.err
	if was == nil {
		d.err = err
	}
	d.mu.Unlock()
	if was != nil {
		return
	}
	d.log.Error("core's database cannot be used", "error", err)
	d.pool.Reset() // connections to a server that went away
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Conn is what a call runs its statements on.
type Conn interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Do runs f, one statement or some that need no transaction. An error is
// ErrUnavailable when the database is away.
func (d *DB) Do(f func(context.Context, Conn) error) error {
	return d.call(func(ctx context.Context) error { return f(ctx, d.pool) })
}

// Tx runs f in a transaction, again when it lost a race with another. The
// notes it leaves are heard once it is committed.
func (d *DB) Tx(f func(context.Context, pgx.Tx) error) error {
	return d.call(func(ctx context.Context) error {
		for try := 1; ; try++ {
			err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error { return f(ctx, tx) })
			var pg *pgconn.PgError
			if try == txTries || !errors.As(err, &pg) || pg.Code != "40001" && pg.Code != "40P01" {
				return err
			}
		}
	})
}

func (d *DB) call(f func(context.Context) error) error {
	if err := d.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	start := time.Now()
	err := wrap(f(ctx))
	d.stats.took(time.Since(start), err)
	if errors.Is(err, ErrUnavailable) {
		d.failed(err)
	}
	return err
}

// wrap makes ErrUnavailable of an error that says the database is away.
func wrap(err error) error {
	if err == nil || errors.Is(err, ErrUnavailable) || !away(err) {
		return err
	}
	return &unavailable{err: err}
}

type unavailable struct{ err error }

func (u *unavailable) Error() string {
	var pg *pgconn.PgError
	var c *pgconn.ConnectError
	switch {
	case errors.As(u.err, &pg) && (pg.Code[:2] == "28" || pg.Code[:2] == "3D"):
		return ErrUnavailable.Error() + ": " + pg.Message + "; if it was never set up, run kigumi db setup"
	case errors.As(u.err, &pg):
		return ErrUnavailable.Error() + ": " + pg.Message
	case errors.As(u.err, &c): // its text names the user and database
		return ErrUnavailable.Error() + ": " + database.Reason(u.err)
	case errors.Is(u.err, context.DeadlineExceeded):
		return ErrUnavailable.Error() + ": it timed out"
	}
	return ErrUnavailable.Error() + ": " + u.err.Error()
}
func (u *unavailable) Is(err error) bool { return err == ErrUnavailable }
func (u *unavailable) Unwrap() error     { return u.err }

func away(err error) bool {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && len(pg.Code) == 5 {
		switch pg.Code[:2] {
		case "08", "53", "28", "3D": // connections, no room for more, sign-in, no such database
			return true
		}
		switch pg.Code {
		case "57P01", "57P02", "57P03", "57P05", "25006", // 25006: a standby not yet promoted
			"55P03", "57014": // waited too long, for a lock or to finish
			return true
		}
		return false
	}
	var c *pgconn.ConnectError
	var n net.Error
	return errors.As(err, &c) || pgconn.SafeToRetry(err) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.As(err, &n) ||
		strings.Contains(err.Error(), "unexpected EOF") || strings.Contains(err.Error(), "conn closed")
}
