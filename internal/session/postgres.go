package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"kigumi.sadman.xyz/kigumi/internal/store"
)

const (
	// rememberFor is how long a replica goes on by what it last read. Notes
	// tell it of changes sooner; this is for one that was missed.
	rememberFor = 5 * time.Second
	// outageFor is how long after it was last read a session, or what core
	// knows of a person, still counts while the database is away.
	outageFor = 5 * time.Minute
	// checkFor bounds a revalidation or a lookup, of a replica that died in the
	// middle of one.
	checkFor = 30 * time.Second

	// maxForgot bounds what remembered keeps of notes.
	maxForgot = 10000

	sessionsTopic = "session"
	peopleTopic   = "person"
)

// Postgres keeps sessions in core's database, for any number of replicas.
// The database's clock decides when they end.
type Postgres struct {
	db     *store.DB
	policy Policy
	now    func() time.Time // this replica's clock: only for what it remembers

	sessions remembered[Session]
	people   remembered[User]
	seeing   sync.Map // by subject: whose Seen is being saved
}

// remembered is what a replica last read, by key.
type remembered[T any] struct {
	mu   sync.Mutex
	by   map[string]memory[T] // by digest of the key, as notes name it
	last time.Time            // when the old ones were last removed

	// gen is raised by each note. What was being read then may be from
	// before it: forgot is the note each key was last forgotten by, and all
	// that everything went stale by.
	gen, all uint64
	forgot   map[string]uint64
}

type memory[T any] struct {
	v    T
	read time.Time
}

// digest names key in a note, which others can hear.
func digest(key string) string {
	sum := sha256.Sum256([]byte("note:" + key))
	return hex.EncodeToString(sum[:16])
}

func (m *remembered[T]) get(key string, now time.Time, within time.Duration) (v T, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	x, ok := m.by[digest(key)]
	if !ok || now.Sub(x.read) >= within {
		return v, false
	}
	return x.v, true
}

func (m *remembered[T]) generation() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.gen
}

// keep remembers v, read since gen. If it was forgotten meanwhile it is not
// kept, and if everything went stale it only serves an outage.
func (m *remembered[T]) keep(key string, v T, now time.Time, gen uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := digest(key)
	if m.forgot[d] > gen {
		return
	}
	if m.by == nil {
		m.by = map[string]memory[T]{}
	}
	if now.Sub(m.last) > time.Minute {
		m.last = now
		for k, x := range m.by {
			if now.Sub(x.read) >= outageFor {
				delete(m.by, k)
			}
		}
		clear(m.forgot)
		m.all = m.gen // a read under way now may be from before one of them
	}
	if m.all > gen {
		now = now.Add(-rememberFor)
	}
	m.by[d] = memory[T]{v, now}
}

func (m *remembered[T]) forget(key string) { m.forgetDigest(digest(key)) }

func (m *remembered[T]) forgetDigest(d string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gen++
	if len(m.forgot) >= maxForgot {
		clear(m.forgot)
		m.all = m.gen
	}
	if m.forgot == nil {
		m.forgot = map[string]uint64{}
	}
	m.forgot[d] = m.gen
	delete(m.by, d)
}

// stale has everything read again, but keeps it for an outage.
func (m *remembered[T]) stale() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gen++
	m.all = m.gen
	for k, x := range m.by {
		if old := time.Now().Add(-rememberFor); x.read.After(old) {
			x.read = old
			m.by[k] = x
		}
	}
}

// NewPostgres keeps sessions in db. file is the sessions.json of a core that
// had no database: it is read in once, the first time. Call it before
// db.Run.
func NewPostgres(db *store.DB, policy Policy, file string) *Postgres {
	s := &Postgres{db: db, policy: policy, now: time.Now}
	hear := func(forget func(string), stale func()) func(string) {
		return func(d string) {
			if d == "" {
				stale()
				return
			}
			forget(d)
		}
	}
	db.OnNote(sessionsTopic, hear(s.sessions.forgetDigest, s.sessions.stale))
	db.OnNote(peopleTopic, hear(s.people.forgetDigest, s.people.stale))
	if file != "" {
		db.First(func(ctx context.Context, tx pgx.Tx) error { return ImportFile(ctx, tx, file) })
		go func() { // once it is committed
			<-db.Ready()
			if _, err := os.Stat(file); err == nil {
				_ = os.Rename(file, file+".imported") // a second read of it changes nothing
			}
		}()
	}
	return s
}

const sessionColumns = `id, provider, identity, external_id, created, auth_time, last_seen, expires, checked, ip, user_agent`

func scanSession(r pgx.Row, more ...any) (*Session, error) {
	x := &Session{}
	var id []byte
	if err := r.Scan(append([]any{&x.ID, &x.Provider, &id, &x.ExternalID, &x.Created, &x.AuthTime, &x.LastSeen, &x.Expires, &x.Checked, &x.IP, &x.UserAgent}, more...)...); err != nil {
		return nil, err
	}
	return x, json.Unmarshal(id, &x.Identity)
}

func asJSON(v any) string {
	b, _ := json.Marshal(v) // plain strings: it never fails
	return string(b)
}

// ended are the sessions a call ended, for Policy.Ended once it is
// committed.
type ended []endedSession

func (s *Postgres) tell(es ended) {
	if s.policy.Ended != nil {
		for _, e := range es {
			s.policy.Ended(e.x, e.why)
		}
	}
}

// expire ends the sessions past their time, of subject or, with "", of
// anyone. The replica whose statement removes one is the one that reports it.
func (s *Postgres) expire(ctx context.Context, q store.Conn, subject string) (ended, error) {
	rows, err := q.Query(ctx, `DELETE FROM sessions WHERE ($1 = '' OR subject = $1) AND (expires <= now() OR last_seen <= now() - $2::interval)
		RETURNING `+sessionColumns+`, expires <= now(), hash`, subject, s.policy.IdleTimeout)
	if err != nil {
		return nil, err
	}
	var hashes []string
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (endedSession, error) {
		var lifetime bool
		var h string
		x, err := scanSession(r, &lifetime, &h)
		if err != nil {
			return endedSession{}, err
		}
		hashes = append(hashes, h)
		why := EndIdle
		if lifetime {
			why = EndLifetime
		}
		return endedSession{*x, why}, nil
	})
	if err != nil {
		return nil, err
	}
	return out, s.forgetAll(ctx, q, hashes)
}

// forgetAll has every replica forget the sessions of hashes.
func (s *Postgres) forgetAll(ctx context.Context, q store.Conn, hashes []string) error {
	for _, h := range hashes {
		s.sessions.forget(h)
		if err := store.Note(ctx, q, sessionsTopic, digest(h)); err != nil {
			return err
		}
	}
	return nil
}

// Create implements Store.
func (s *Postgres) Create(provider string, id Identity, externalID string, notAfter, authTime time.Time, ip, userAgent, replaces string) (string, *Session, error) {
	token := random(32)
	var x *Session
	var es ended
	err := s.db.Tx(func(ctx context.Context, tx pgx.Tx) (err error) {
		es = nil
		// One sign-in of a person at a time, so MaxPerUser holds.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('session:' || $1, 0))`, id.Subject); err != nil {
			return err
		}
		if es, err = s.expire(ctx, tx, id.Subject); err != nil {
			return err
		}
		if replaces != "" {
			if _, err := s.end(ctx, tx, `hash = $1`, Hash(replaces)); err != nil {
				return err
			}
		}
		var until, proved *time.Time
		if !notAfter.IsZero() {
			until = &notAfter
		}
		if !authTime.IsZero() {
			proved = &authTime
		}
		x, err = scanSession(tx.QueryRow(ctx, `INSERT INTO sessions (hash, id, provider, subject, identity, external_id, created, auth_time, last_seen, expires, checked, ip, user_agent)
			VALUES ($1, $2, $3, $4, $5::text::jsonb, $6, clock_timestamp(), LEAST($7::timestamptz, now()), now(), LEAST($8::timestamptz, now() + $9::interval), now(), $10, $11) RETURNING `+sessionColumns,
			Hash(token), random(16), provider, id.Subject, asJSON(id), externalID, proved, until, s.policy.MaxAge, ip, userAgent))
		if err != nil {
			return err
		}
		over, err := s.end(ctx, tx, `hash IN (SELECT hash FROM sessions WHERE subject = $1 ORDER BY created DESC, hash OFFSET $2)`, id.Subject, s.policy.MaxPerUser)
		for _, o := range over {
			es = append(es, endedSession{*o, EndLimit})
		}
		return err
	})
	if err != nil {
		return "", nil, err
	}
	s.tell(es)
	return token, x, nil
}

// end removes the sessions of where and has every replica forget them.
func (s *Postgres) end(ctx context.Context, q store.Conn, where string, args ...any) ([]*Session, error) {
	rows, err := q.Query(ctx, `DELETE FROM sessions WHERE `+where+` RETURNING `+sessionColumns+`, hash`, args...)
	if err != nil {
		return nil, err
	}
	var hashes []string
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*Session, error) {
		var h string
		x, err := scanSession(r, &h)
		hashes = append(hashes, h)
		return x, err
	})
	if err != nil {
		return nil, err
	}
	return out, s.forgetAll(ctx, q, hashes)
}

func (s *Postgres) endOnly(where string, args ...any) (out []*Session, err error) {
	err = s.db.Tx(func(ctx context.Context, tx pgx.Tx) (err error) {
		out, err = s.end(ctx, tx, where, args...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func one(out []*Session, err error) (*Session, error) {
	if err != nil || len(out) == 0 {
		return nil, err
	}
	return out[0], nil
}

// Lookup implements Store. What was read less than rememberFor ago is not
// read again.
func (s *Postgres) Lookup(token string) (*Session, bool, error) {
	if token == "" {
		return nil, false, nil
	}
	h, now := Hash(token), s.now()
	if x, ok := s.sessions.get(h, now, rememberFor); ok && now.Before(x.Expires) {
		return &x, true, nil
	}
	gen := s.sessions.generation()
	var x *Session
	var over bool
	err := s.db.Do(func(ctx context.Context, q store.Conn) (err error) {
		var idle time.Duration
		x, err = scanSession(q.QueryRow(ctx, `SELECT `+sessionColumns+`, expires <= now() OR last_seen <= now() - $2::interval, now() - last_seen FROM sessions WHERE hash = $1`, h, s.policy.IdleTimeout), &over, &idle)
		if err == nil && !over && idle >= touchEvery {
			_, err = q.Exec(ctx, `UPDATE sessions SET last_seen = now() WHERE hash = $1`, h)
		}
		return err
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		s.sessions.forget(h)
		return nil, false, nil
	case errors.Is(err, ErrUnavailable):
		if x, ok := s.sessions.get(h, now, outageFor); ok && now.Before(x.Expires) {
			return &x, true, nil
		}
		return nil, false, err
	case err != nil:
		return nil, false, err
	case over:
		s.sessions.forget(h)
		return nil, false, s.sweep(x.Identity.Subject)
	}
	s.sessions.keep(h, *x, now, gen)
	return x, true, nil
}

// sweep ends the sessions past their time, of subject or anyone.
func (s *Postgres) sweep(subject string) error {
	var es ended
	err := s.db.Tx(func(ctx context.Context, tx pgx.Tx) (err error) {
		es, err = s.expire(ctx, tx, subject)
		return err
	})
	if err != nil {
		return err
	}
	s.tell(es)
	return nil
}

// Delete implements Store.
func (s *Postgres) Delete(token string) (*Session, error) {
	if token == "" {
		return nil, nil
	}
	return one(s.endOnly(`hash = $1`, Hash(token)))
}

const inForce = `expires > now() AND last_seen > now() - `

// Active implements Store.
func (s *Postgres) Active() (n int, err error) {
	err = s.db.Do(func(ctx context.Context, q store.Conn) error {
		return q.QueryRow(ctx, `SELECT count(*) FROM sessions WHERE `+inForce+`$1::interval`, s.policy.IdleTimeout).Scan(&n)
	})
	return n, err
}

// List implements Store.
func (s *Postgres) List(subject string) (out []Session, err error) {
	err = s.db.Do(func(ctx context.Context, q store.Conn) error {
		rows, err := q.Query(ctx, `SELECT `+sessionColumns+` FROM sessions WHERE subject = $1 AND `+inForce+`$2::interval ORDER BY last_seen DESC, created DESC`, subject, s.policy.IdleTimeout)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Session, error) {
			x, err := scanSession(r)
			if err != nil {
				return Session{}, err
			}
			return *x, nil
		})
		return err
	})
	return out, err
}

// Get implements Store.
func (s *Postgres) Get(id string) (x *Session, ok bool, err error) {
	err = s.db.Do(func(ctx context.Context, q store.Conn) (err error) {
		x, err = scanSession(q.QueryRow(ctx, `SELECT `+sessionColumns+` FROM sessions WHERE id = $1 AND `+inForce+`$2::interval`, id, s.policy.IdleTimeout))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	return x, err == nil, err
}

// DeleteID implements Store.
func (s *Postgres) DeleteID(id string) (*Session, error) {
	if id == "" {
		return nil, nil
	}
	return one(s.endOnly(`id = $1`, id))
}

// DeleteUser implements Store.
func (s *Postgres) DeleteUser(subject string) ([]*Session, error) {
	return s.endOnly(`subject = $1`, subject)
}

// EndExternal implements Store.
func (s *Postgres) EndExternal(provider, externalID string) ([]*Session, error) {
	if externalID == "" {
		return nil, nil
	}
	return s.endOnly(`provider = $1 AND external_id = $2`, provider, externalID)
}

// StartCheck implements Store: one replica at a time checks a session. It is
// false while the database is away.
func (s *Postgres) StartCheck(token string, every time.Duration) bool {
	h, now := Hash(token), s.now()
	if x, ok := s.sessions.get(h, now, rememberFor); ok && now.Sub(x.Checked) < every {
		return false
	}
	var n int64
	err := s.db.Do(func(ctx context.Context, q store.Conn) error {
		t, err := q.Exec(ctx, `UPDATE sessions SET checking_until = now() + $3::interval
			WHERE hash = $1 AND checked <= now() - $2::interval AND (checking_until IS NULL OR checking_until <= now())`, h, every, checkFor)
		n = t.RowsAffected()
		return err
	})
	return err == nil && n == 1
}

// EndCheck implements Store. The other replicas hear only of a new identity:
// the database commits notes one after another, and everyone who signed in at
// the same time is checked at the same time.
func (s *Postgres) EndCheck(token string, answered bool, id *Identity) error {
	h := Hash(token)
	if answered && id == nil {
		_, err := s.endOnly(`hash = $1`, h)
		return err
	}
	err := s.db.Tx(func(ctx context.Context, tx pgx.Tx) error {
		if !answered {
			_, err := tx.Exec(ctx, `UPDATE sessions SET checking_until = NULL WHERE hash = $1`, h)
			return err
		}
		var changed bool
		err := tx.QueryRow(ctx, `UPDATE sessions s SET checking_until = NULL, checked = now(), identity = $2::text::jsonb
			FROM (SELECT hash, identity FROM sessions WHERE hash = $1 FOR UPDATE) old WHERE s.hash = old.hash
			RETURNING s.identity <> old.identity`, h, asJSON(id)).Scan(&changed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // it ended meanwhile
		}
		if err != nil || !changed {
			return err
		}
		return s.forgetAll(ctx, tx, []string{h})
	})
	s.sessions.forget(h) // Checked is new here
	return err
}

// Run ends the sessions and sign-ins past their time, every minute until
// stop is closed. Each replica does: what one removed, the others do not find.
func (s *Postgres) Run(stop <-chan struct{}, logErr func(error)) {
	t := time.NewTicker(touchEvery)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		err := s.sweep("")
		if err == nil {
			err = s.db.Do(func(ctx context.Context, q store.Conn) error {
				_, err := q.Exec(ctx, `DELETE FROM logins WHERE expires <= now()`)
				return err
			})
		}
		if err != nil && !errors.Is(err, ErrUnavailable) { // the store itself reports that
			logErr(err)
		}
	}
}

// SeenUser implements Store. It is called with every request, so it writes
// only what is new, and Seen once every touchEvery. While the database is
// away nothing is noted, which only leaves Seen older.
func (s *Postgres) SeenUser(provider string, id Identity, _ time.Time) error {
	now := s.now()
	unchanged := func(u *User) bool { return u.Provider == provider && sameIdentity(u.Identity, id) }
	if old, ok := s.people.get(id.Subject, now, outageFor); ok && unchanged(&old) {
		if now.Sub(old.Seen) < touchEvery {
			return nil
		}
		// Of their requests at this moment, one moves Seen on.
		if _, busy := s.seeing.LoadOrStore(id.Subject, true); busy {
			return nil
		}
		defer s.seeing.Delete(id.Subject)
	}
	gen := s.people.generation()
	var u *User
	var recent bool
	// Not remembered is not new: a note has the replica that sent it forget
	// them too. Without this read, each save would lead to the next.
	err := s.db.Do(func(ctx context.Context, q store.Conn) (err error) {
		u, err = scanUser(q.QueryRow(ctx, `SELECT `+userColumns+`, seen > now() - $2::interval FROM people WHERE subject = $1`, id.Subject, touchEvery), &recent)
		return err
	})
	if err == nil && unchanged(u) && recent {
		s.people.keep(id.Subject, *u, now, gen)
		return nil
	}
	if err == nil || errors.Is(err, pgx.ErrNoRows) {
		changed := err != nil || !unchanged(u)
		err = s.db.Tx(func(ctx context.Context, tx pgx.Tx) (err error) {
			u, err = scanUser(tx.QueryRow(ctx, `INSERT INTO people (subject, provider, identity, seen) VALUES ($1, $2, $3::text::jsonb, now())
				ON CONFLICT (subject) DO UPDATE SET provider = excluded.provider, identity = excluded.identity, seen = excluded.seen RETURNING `+userColumns, id.Subject, provider, asJSON(id)))
			if err == nil && changed {
				err = store.Note(ctx, tx, peopleTopic, digest(id.Subject))
			}
			return err
		})
	}
	switch {
	case errors.Is(err, ErrUnavailable):
		return nil
	case err != nil:
		return err
	}
	s.people.keep(id.Subject, *u, now, gen)
	return nil
}

const userColumns = `provider, identity, seen, checked, timezone, theme`

func scanUser(r pgx.Row, more ...any) (*User, error) {
	u := &User{}
	var id []byte
	var checked *time.Time
	if err := r.Scan(append([]any{&u.Provider, &id, &u.Seen, &checked, &u.Timezone, &u.Theme}, more...)...); err != nil {
		return nil, err
	}
	if checked != nil {
		u.Checked = *checked
	}
	return u, json.Unmarshal(id, &u.Identity)
}

// changePerson runs an update of sub's row and has every replica forget it.
func (s *Postgres) changePerson(sub, sql string, args ...any) (n int64, err error) {
	err = s.db.Tx(func(ctx context.Context, tx pgx.Tx) error {
		t, err := tx.Exec(ctx, sql, append([]any{sub}, args...)...)
		if n = t.RowsAffected(); err != nil || n == 0 {
			return err
		}
		return store.Note(ctx, tx, peopleTopic, digest(sub))
	})
	s.people.forget(sub)
	return n, err
}

// CheckedUser implements Store.
func (s *Postgres) CheckedUser(sub string, _ time.Time) {
	_, _ = s.changePerson(sub, `UPDATE people SET checked = now() WHERE subject = $1`)
}

// User implements Store.
func (s *Postgres) User(sub string) (User, bool, error) {
	now := s.now()
	if u, ok := s.people.get(sub, now, rememberFor); ok {
		return u, true, nil
	}
	gen := s.people.generation()
	var u *User
	err := s.db.Do(func(ctx context.Context, q store.Conn) (err error) {
		u, err = scanUser(q.QueryRow(ctx, `SELECT `+userColumns+` FROM people WHERE subject = $1`, sub))
		return err
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return User{}, false, nil
	case errors.Is(err, ErrUnavailable):
		if u, ok := s.people.get(sub, now, outageFor); ok {
			return u, true, nil
		}
		return User{}, false, err
	case err != nil:
		return User{}, false, err
	}
	s.people.keep(sub, *u, now, gen)
	return *u, true, nil
}

// SetPreferences implements Store.
func (s *Postgres) SetPreferences(sub, zone, theme string) (bool, error) {
	n, err := s.changePerson(sub, `UPDATE people SET timezone = $2, theme = $3 WHERE subject = $1`, zone, theme)
	return n > 0, err
}

// ForgetUser implements Store.
func (s *Postgres) ForgetUser(sub string) error {
	_, err := s.changePerson(sub, `DELETE FROM people WHERE subject = $1`)
	return err
}

// StartUserLookup implements Store: one replica at a time asks. It is false
// while the database is away.
func (s *Postgres) StartUserLookup(sub string) bool {
	var n int64
	err := s.db.Do(func(ctx context.Context, q store.Conn) error {
		t, err := q.Exec(ctx, `UPDATE people SET looking_until = now() + $2::interval WHERE subject = $1 AND (looking_until IS NULL OR looking_until <= now())`, sub, checkFor)
		n = t.RowsAffected()
		return err
	})
	return err == nil && n == 1
}

// EndUserLookup implements Store.
func (s *Postgres) EndUserLookup(sub string) {
	_ = s.db.Do(func(ctx context.Context, q store.Conn) error {
		_, err := q.Exec(ctx, `UPDATE people SET looking_until = NULL WHERE subject = $1`, sub)
		return err
	})
}

// PostgresLogins keeps sign-ins in progress in core's database, so a browser
// can start at one replica and come back to another. The Postgres of the same
// database removes those past their time.
type PostgresLogins struct{ db *store.DB }

// NewPostgresLogins keeps sign-ins in progress in db.
func NewPostgresLogins(db *store.DB) *PostgresLogins { return &PostgresLogins{db} }

// Start implements Logins.
func (l *PostgresLogins) Start(provider, next string, reauth bool) (id, secret string, err error) {
	id, secret = random(16), random(32)
	err = l.db.Do(func(ctx context.Context, q store.Conn) error {
		t, err := q.Exec(ctx, `INSERT INTO logins (id, provider, next, reauth, secret, expires)
			SELECT $1, $2, $3, $4, $5, now() + $6::interval WHERE (SELECT count(*) FROM logins WHERE expires > now()) < $7`, Hash(id), provider, next, reauth, Hash(secret), LoginTTL, maxLogins)
		if err == nil && t.RowsAffected() == 0 {
			return ErrTooManyLogins
		}
		return err
	})
	if err != nil {
		return "", "", err
	}
	return id, secret, nil
}

// Ticket implements Logins.
func (l *PostgresLogins) Ticket(id, provider string, who Identity, externalID string, notAfter, authTime time.Time) (string, error) {
	ticket := random(32)
	at := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}
	err := l.db.Do(func(ctx context.Context, q store.Conn) error {
		t, err := q.Exec(ctx, `UPDATE logins SET ticket = $3, identity = $4::text::jsonb, external_id = $5, not_after = $6, auth_time = $7, expires = now() + $8::interval
			WHERE id = $1 AND provider = $2 AND ticket IS NULL AND expires > now()`, Hash(id), provider, Hash(ticket), asJSON(who), externalID, at(notAfter), at(authTime), TicketTTL)
		if err == nil && t.RowsAffected() == 0 {
			return ErrNoLogin
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return ticket, nil
}

// Redeem implements Logins.
func (l *PostgresLogins) Redeem(ticket, secret string) (*Login, error) {
	x := &Login{}
	err := l.db.Do(func(ctx context.Context, q store.Conn) error {
		var id []byte
		var notAfter, authTime *time.Time
		var good bool
		err := q.QueryRow(ctx, `DELETE FROM logins WHERE ticket = $1 RETURNING provider, next, reauth, identity, external_id, not_after, auth_time, expires > now() AND secret = $2`, Hash(ticket), Hash(secret)).
			Scan(&x.Provider, &x.Next, &x.Reauth, &id, &x.ExternalID, &notAfter, &authTime, &good)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !good {
			return ErrBadTicket
		}
		if err != nil {
			return err
		}
		if notAfter != nil {
			x.NotAfter = *notAfter
		}
		if authTime != nil {
			x.AuthTime = *authTime
		}
		return json.Unmarshal(id, &x.Identity)
	})
	if err != nil {
		return nil, err
	}
	return x, nil
}

// ImportFile reads the sessions and people of a sessions.json into the
// database, unless that file was read in before. What the database has
// already stays. No file is no error.
func ImportFile(ctx context.Context, tx pgx.Tx, path string) error {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read in sessions: %w", err)
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return fmt.Errorf("read in sessions %s: %w", path, err)
	}
	sum := sha256.Sum256(b)
	t, err := tx.Exec(ctx, `INSERT INTO imports (hash) VALUES ($1) ON CONFLICT DO NOTHING`, hex.EncodeToString(sum[:]))
	if err != nil || t.RowsAffected() == 0 {
		return err
	}
	for h, x := range f.Sessions {
		if _, err := tx.Exec(ctx, `INSERT INTO sessions (hash, id, provider, subject, identity, external_id, created, auth_time, last_seen, expires, checked, ip, user_agent)
			VALUES ($1, $2, $3, $4, $5::text::jsonb, $6, $7, $8, $9, $10, $11, $12, $13) ON CONFLICT DO NOTHING`,
			h, x.ID, x.Provider, x.Identity.Subject, asJSON(x.Identity), x.ExternalID, x.Created, x.AuthTime, x.LastSeen, x.Expires, x.Checked, x.IP, x.UserAgent); err != nil {
			return err
		}
	}
	return PutPeople(ctx, tx, slices.Collect(func(yield func(User) bool) {
		for _, u := range f.Users {
			if !yield(*u) {
				return
			}
		}
	}))
}

// PutPeople adds what core knows of people; those there already stay.
func PutPeople(ctx context.Context, q store.Conn, us []User) error {
	for _, u := range us {
		var checked *time.Time
		if !u.Checked.IsZero() {
			checked = &u.Checked
		}
		if _, err := q.Exec(ctx, `INSERT INTO people (subject, provider, identity, seen, checked, timezone, theme) VALUES ($1, $2, $3::text::jsonb, $4, $5, $6, $7) ON CONFLICT DO NOTHING`,
			u.Identity.Subject, u.Provider, asJSON(u.Identity), u.Seen, checked, u.Timezone, u.Theme); err != nil {
			return err
		}
	}
	return nil
}

// People is all core knows of people, by name.
func People(ctx context.Context, q store.Conn) ([]User, error) {
	rows, err := q.Query(ctx, `SELECT `+userColumns+` FROM people ORDER BY subject`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (User, error) {
		u, err := scanUser(r)
		if err != nil {
			return User{}, err
		}
		return *u, nil
	})
}
