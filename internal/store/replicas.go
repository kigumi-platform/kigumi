package store

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// SeenEvery is how often a replica says that it runs.
	SeenEvery = 10 * time.Second
	// AliveFor is how long after that a replica still counts as running.
	AliveFor = 3 * SeenEvery
	// keysFor is how long a replica's key is good after it was last seen. What
	// it signed ends within minutes. The rest is for a database that was
	// away, when no replica could say that it runs.
	keysFor = time.Hour
	// othersWait is longer than a replica takes to find the database back.
	othersWait = 3 * time.Second
)

// Replica is one running core.
type Replica struct {
	ID         string // made by Join; new with each start
	Name       string
	Version    string
	ConfigHash string
	KeyID      string
	PublicKey  ed25519.PublicKey
	Started    time.Time
	Seen       time.Time
	// ConfigSince is when it took this config.
	ConfigSince time.Time
	// Alive is false for one that was not seen for a while.
	Alive bool
}

// Replicas are the replicas of core that share the database, and the public
// keys they sign with.
type Replicas struct {
	db   *DB
	self Replica
	hash func() string // of the config, which a reload changes
	back chan struct{} // the database is back: say at once that this replica runs

	behind  atomic.Bool // an older replica runs
	mixed   bool        // the replicas that run had different configs
	settled func()      // see OnSettled
	report  atomic.Pointer[func() []byte]

	mu      sync.Mutex // held while reading, so a reader never gets an answer older than its question
	keys    map[string]ed25519.PublicKey
	started time.Time // when the last read of keys began
}

// Join adds self, with the config hash answers, to the replicas: at the store's first use, so its key is
// there before it signs anything others check, and again whenever its row
// went missing. Call it before db.Run.
func Join(db *DB, self Replica, hash func() string) *Replicas {
	self.ID = rand.Text()
	c := &Replicas{db: db, self: self, hash: hash, back: make(chan struct{}, 1), keys: map[string]ed25519.PublicKey{}}
	db.OnNote("replicas", func(v string) {
		if v != "" {
			return
		}
		select {
		case c.back <- struct{}{}:
		default:
		}
	})
	db.First(func(ctx context.Context, tx pgx.Tx) error { return c.say(ctx, tx) })
	return c
}

// Others is the other replicas that run, oldest first. After the database was
// away, one may need a moment to say that it still runs: one that was not
// seen for a while is given it.
func (c *Replicas) Others() ([]Replica, error) {
	for end := time.Now().Add(othersWait); ; time.Sleep(othersWait / 10) {
		all, err := c.List()
		if err != nil {
			return nil, err
		}
		var out []Replica
		quiet := false
		for _, x := range all {
			switch {
			case x.ID == c.self.ID:
			case x.Alive:
				out = append(out, x)
			default:
				quiet = true
			}
		}
		if !quiet || time.Now().After(end) {
			return out, nil
		}
	}
}

// Name is this replica's.
func (c *Replicas) Name() string { return c.self.Name }

// Joined is closed once the other replicas can check what this one signs.
func (c *Replicas) Joined() <-chan struct{} { return c.db.Ready() }

// ID is this replica's.
func (c *Replicas) ID() string { return c.self.ID }

func (c *Replicas) say(ctx context.Context, q Conn) error {
	s := c.self
	var report *string
	if f := c.report.Load(); f != nil {
		r := string((*f)())
		report = &r
	}
	_, err := q.Exec(ctx, `INSERT INTO replicas AS r (id, name, version, config_hash, key_id, public_key, report) VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (id) DO UPDATE SET seen = now(), config_hash = excluded.config_hash, report = excluded.report,
			config_since = CASE WHEN r.config_hash = excluded.config_hash THEN r.config_since ELSE now() END`, s.ID, s.Name, s.Version, c.hash(), s.KeyID, []byte(s.PublicKey), report)
	return err
}

// Share has f's JSON kept with this replica, for the others' Reports.
func (c *Replicas) Share(f func() []byte) {
	c.report.Store(&f)
	c.Touch()
}

// Touch has this replica share what changed now, not at its next turn.
func (c *Replicas) Touch() {
	select {
	case c.back <- struct{}{}:
	default:
	}
}

// Reported is a replica and what it shares, nil for nothing yet.
type Reported struct {
	Replica
	Report []byte
}

// Reports is List with what each replica shares, and the database's time.
func (c *Replicas) Reports() (out []Reported, now time.Time, err error) {
	err = c.db.Do(func(ctx context.Context, q Conn) error {
		if err := q.QueryRow(ctx, `SELECT now()`).Scan(&now); err != nil {
			return err
		}
		rows, err := q.Query(ctx, `SELECT id, name, version, config_hash, config_since, started, seen, seen > now() - $1::interval, report FROM replicas WHERE stopped IS NULL ORDER BY started, id`, AliveFor)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (x Reported, err error) {
			err = r.Scan(&x.ID, &x.Name, &x.Version, &x.ConfigHash, &x.ConfigSince, &x.Started, &x.Seen, &x.Alive, &x.Report)
			return x, err
		})
		return err
	})
	return out, now, err
}

// Run says that this replica runs until ctx ends, then that it stopped, and
// removes replicas long gone.
func (c *Replicas) Run(ctx context.Context) {
	t := time.NewTicker(SeenEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			select {
			case <-c.db.Ready():
				_ = c.db.Do(func(ctx context.Context, q Conn) error {
					_, err := q.Exec(ctx, `UPDATE replicas SET seen = now(), stopped = now() WHERE id = $1`, c.self.ID)
					return err
				})
			default:
			}
			return
		case <-t.C:
		case <-c.back:
		}
		_ = c.db.Do(func(ctx context.Context, q Conn) error { // tried again at the next tick
			if err := c.say(ctx, q); err != nil {
				return err
			}
			_, err := q.Exec(ctx, `DELETE FROM replicas WHERE seen < now() - $1::interval`, keysFor)
			return err
		})
		c.compare()
	}
}

// First says whether this replica is the oldest that runs, as last seen: the
// one that does what only one has to. For a moment two may be, or none, as
// one stops.
func (c *Replicas) First() bool { return !c.behind.Load() }

// OnSettled has f called when the replicas that run have one config again,
// after some had another, as in a rolling change of kigumi.yml. Call it
// before Run.
func (c *Replicas) OnSettled(f func()) { c.settled = f }

// compare finds this replica's place among those that run. While the
// database is away it stays.
func (c *Replicas) compare() {
	all, err := c.List()
	if err != nil {
		return
	}
	all = slices.DeleteFunc(all, func(x Replica) bool { return !x.Alive })
	if len(all) == 0 {
		return
	}
	c.behind.Store(all[0].ID != c.self.ID)
	mixed := slices.ContainsFunc(all, func(x Replica) bool { return x.ConfigHash != all[0].ConfigHash })
	if c.mixed && !mixed && c.settled != nil {
		c.settled()
	}
	c.mixed = mixed
}

// List is the replicas that did not say they stopped, oldest first.
func (c *Replicas) List() ([]Replica, error) {
	var out []Replica
	err := c.db.Do(func(ctx context.Context, q Conn) error {
		rows, err := q.Query(ctx, `SELECT id, name, version, config_hash, key_id, public_key, started, seen, seen > now() - $1::interval FROM replicas WHERE stopped IS NULL ORDER BY started, id`, AliveFor)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (x Replica, err error) {
			var key []byte
			err = r.Scan(&x.ID, &x.Name, &x.Version, &x.ConfigHash, &x.KeyID, &key, &x.Started, &x.Seen, &x.Alive)
			x.PublicKey = key
			return x, err
		})
		return err
	})
	return out, err
}

// Key is the public key id of another replica, nil when no replica has it.
func (c *Replicas) Key(id string) ed25519.PublicKey {
	asked := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, ok := c.keys[id]; ok {
		return k
	}
	c.readLocked(asked)
	return c.keys[id]
}

// Keys are the replicas' public keys by id, this one's too once it joined.
// While the database is away they are those last known.
func (c *Replicas) Keys() map[string]ed25519.PublicKey {
	asked := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readLocked(asked)
	return c.keys // replaced, never changed
}

// readLocked reads the keys, unless another caller's read began after
// asked.
func (c *Replicas) readLocked(asked time.Time) {
	if c.started.After(asked) {
		return
	}
	began := time.Now()
	keys := map[string]ed25519.PublicKey{}
	err := c.db.Do(func(ctx context.Context, q Conn) error {
		rows, err := q.Query(ctx, `SELECT key_id, public_key FROM replicas WHERE seen > now() - $1::interval`, keysFor)
		if err != nil {
			return err
		}
		var id string
		var key []byte
		_, err = pgx.ForEachRow(rows, []any{&id, &key}, func() error {
			if len(key) == ed25519.PublicKeySize {
				keys[id] = append(ed25519.PublicKey{}, key...)
			}
			return nil
		})
		return err
	})
	if err == nil {
		c.keys, c.started = keys, began
	}
}
