package store

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// SeenEvery is how often a copy says that it runs.
	SeenEvery = 10 * time.Second
	// AliveFor is how long after that a copy still counts as running.
	AliveFor = 3 * SeenEvery
	// keysFor is how long a copy's key is good after it was last seen. What
	// it signed ends within minutes. The rest is for a database that was
	// away, when no copy could say that it runs.
	keysFor = time.Hour
	// othersWait is longer than a copy takes to find the database back.
	othersWait = 3 * time.Second
)

// Copy is one running core.
type Copy struct {
	ID         string // made by Join; new with each start
	Name       string
	Version    string
	ConfigHash string
	KeyID      string
	PublicKey  ed25519.PublicKey
	Started    time.Time
	Seen       time.Time
	// Alive is false for one that was not seen for a while.
	Alive bool
}

// Copies are the copies of core that share the database, and the public
// keys they sign with.
type Copies struct {
	db   *DB
	self Copy
	hash func() string // of the config, which a reload changes
	back chan struct{} // the database is back: say at once that this copy runs

	mu      sync.Mutex // held while reading, so a reader never gets an answer older than its question
	keys    map[string]ed25519.PublicKey
	started time.Time // when the last read of keys began
}

// Join adds self, with the config hash answers, to the copies: at the store's first use, so its key is
// there before it signs anything others check, and again whenever its row
// went missing. Call it before db.Run.
func Join(db *DB, self Copy, hash func() string) *Copies {
	self.ID = rand.Text()
	c := &Copies{db: db, self: self, hash: hash, back: make(chan struct{}, 1), keys: map[string]ed25519.PublicKey{}}
	db.OnNote("copies", func(v string) {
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

// Others is the other copies that run, oldest first. After the database was
// away, one may need a moment to say that it still runs: one that was not
// seen for a while is given it.
func (c *Copies) Others() ([]Copy, error) {
	for end := time.Now().Add(othersWait); ; time.Sleep(othersWait / 10) {
		all, err := c.List()
		if err != nil {
			return nil, err
		}
		var out []Copy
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

// Name is this copy's.
func (c *Copies) Name() string { return c.self.Name }

// Joined is closed once the other copies can check what this one signs.
func (c *Copies) Joined() <-chan struct{} { return c.db.Ready() }

// ID is this copy's.
func (c *Copies) ID() string { return c.self.ID }

func (c *Copies) say(ctx context.Context, q Conn) error {
	s := c.self
	_, err := q.Exec(ctx, `INSERT INTO copies (id, name, version, config_hash, key_id, public_key) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (id) DO UPDATE SET seen = now(), config_hash = excluded.config_hash`, s.ID, s.Name, s.Version, c.hash(), s.KeyID, []byte(s.PublicKey))
	return err
}

// Run says that this copy runs until ctx ends, then that it stopped, and
// removes copies long gone.
func (c *Copies) Run(ctx context.Context) {
	t := time.NewTicker(SeenEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			select {
			case <-c.db.Ready():
				_ = c.db.Do(func(ctx context.Context, q Conn) error {
					_, err := q.Exec(ctx, `UPDATE copies SET seen = now(), stopped = now() WHERE id = $1`, c.self.ID)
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
			_, err := q.Exec(ctx, `DELETE FROM copies WHERE seen < now() - $1::interval`, keysFor)
			return err
		})
	}
}

// List is the copies that did not say they stopped, oldest first.
func (c *Copies) List() ([]Copy, error) {
	var out []Copy
	err := c.db.Do(func(ctx context.Context, q Conn) error {
		rows, err := q.Query(ctx, `SELECT id, name, version, config_hash, key_id, public_key, started, seen, seen > now() - $1::interval FROM copies WHERE stopped IS NULL ORDER BY started, id`, AliveFor)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (x Copy, err error) {
			var key []byte
			err = r.Scan(&x.ID, &x.Name, &x.Version, &x.ConfigHash, &x.KeyID, &key, &x.Started, &x.Seen, &x.Alive)
			x.PublicKey = key
			return x, err
		})
		return err
	})
	return out, err
}

// Key is the public key id of another copy, nil when no copy has it.
func (c *Copies) Key(id string) ed25519.PublicKey {
	asked := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, ok := c.keys[id]; ok {
		return k
	}
	c.readLocked(asked)
	return c.keys[id]
}

// Keys are the copies' public keys by id, this one's too once it joined.
// While the database is away they are those last known.
func (c *Copies) Keys() map[string]ed25519.PublicKey {
	asked := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readLocked(asked)
	return c.keys // replaced, never changed
}

// readLocked reads the keys, unless another caller's read began after
// asked.
func (c *Copies) readLocked(asked time.Time) {
	if c.started.After(asked) {
		return
	}
	began := time.Now()
	keys := map[string]ed25519.PublicKey{}
	err := c.db.Do(func(ctx context.Context, q Conn) error {
		rows, err := q.Query(ctx, `SELECT key_id, public_key FROM copies WHERE seen > now() - $1::interval`, keysFor)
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
