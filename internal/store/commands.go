package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Commands are how a replica has the others do something. The replica that asks
// holds the turn (Begin), asks one replica at a time (Ask) and waits for its
// answer. The others take what they are asked (Run). A replica is asked by its
// id, which is new with each start, so none does what was asked of the one
// before it.

const (
	// commandLease is how long a turn lasts after the last sign of life of
	// the replica that has it, or of one that works for it.
	commandLease = 30 * time.Second
	// commandsKept is how long commands stay after they were asked.
	commandsKept = 24 * time.Hour

	commandsNote = "commands"
)

// CommandKind is what a command has a replica do.
type CommandKind string

const (
	CommandReload  CommandKind = "reload"
	CommandRestart CommandKind = "restart"
)

// Command is one of Commands. AskedBy and AskedOn, a person and a replica's
// name, are for the records only.
type Command struct {
	ID               string
	Kind             CommandKind
	Plugin           string
	AskedBy, AskedOn string
}

var (
	// ErrGone is a replica that stopped, or was not seen for a while.
	ErrGone = errors.New("the replica stopped")
	// ErrNotTaken is a replica that did not take a command. It never will.
	ErrNotTaken = errors.New("the replica did not take the command")
	// ErrNoAnswer is a replica that took a command and is not done in time.
	ErrNoAnswer = errors.New("the replica did not finish in time")
	// ErrTurnLost is a turn that ran out, as the database was away.
	ErrTurnLost = errors.New("the turn ran out")
)

// BusyError is another command that is under way.
type BusyError struct{ Command Command }

func (e *BusyError) Error() string { return "another " + string(e.Command.Kind) + " is under way" }

// CommandOptions are for NewCommands; zero values take the defaults.
type CommandOptions struct {
	// Poll is how often a replica looks for commands and answers without a
	// note, every second by default.
	Poll time.Duration
	// TakeWithin is how long a replica has to take a command, DoWithin how
	// long to do it.
	TakeWithin, DoWithin time.Duration
	// Deaf has it hear no notes, as behind a connection pooler that passes
	// none on. For tests.
	Deaf bool
}

// Commands passes commands between the replicas.
type Commands struct {
	db       *DB
	replicas *Replicas
	o        CommandOptions

	mu   sync.Mutex
	news chan struct{} // closed at the next note
}

// NewCommands is the commands between replicas. Call it before db.Run.
func NewCommands(db *DB, replicas *Replicas, o CommandOptions) *Commands {
	if o.Poll == 0 {
		o.Poll = time.Second
	}
	if o.TakeWithin == 0 {
		o.TakeWithin = 10 * time.Second
	}
	if o.DoWithin == 0 {
		o.DoWithin = 3 * time.Minute
	}
	c := &Commands{db: db, replicas: replicas, o: o, news: make(chan struct{})}
	if !o.Deaf {
		db.OnNote(commandsNote, func(string) {
			c.mu.Lock()
			defer c.mu.Unlock()
			close(c.news)
			c.news = make(chan struct{})
		})
	}
	return c
}

// heard is closed at the next note. Get it before you look.
func (c *Commands) heard() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.news
}

// pause waits for a note, or a while without one.
func (c *Commands) pause(ctx context.Context, news <-chan struct{}) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-news:
	case <-time.After(c.o.Poll):
	}
	return nil
}

// Turn is the right to ask the replicas, which one replica has at a time.
type Turn struct {
	c  *Commands
	ID string
}

// Begin takes the turn for a command, or answers a *BusyError.
func (c *Commands) Begin(kind CommandKind, plugin, by string) (*Turn, error) {
	id := rand.Text()
	err := c.db.Tx(func(ctx context.Context, tx pgx.Tx) error {
		// So of two replicas that begin at once, one sees the other.
		if _, err := tx.Exec(ctx, `LOCK TABLE commands IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		var b BusyError
		err := tx.QueryRow(ctx, `SELECT id, kind, plugin, asked_by, asked_on FROM commands WHERE finished IS NULL AND expires > clock_timestamp() AND id <> $1 LIMIT 1`, id).
			Scan(&b.Command.ID, &b.Command.Kind, &b.Command.Plugin, &b.Command.AskedBy, &b.Command.AskedOn)
		if err == nil {
			return &b
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		_, err = tx.Exec(ctx, `INSERT INTO commands (id, kind, plugin, asked_by, asked_on, expires) VALUES ($1, $2, $3, $4, $5, clock_timestamp() + $6::interval)`,
			id, kind, plugin, by, c.replicas.self.Name, commandLease)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &Turn{c: c, ID: id}, nil
}

// Wait waits until another turn may have ended, for a Begin that was busy.
func (c *Commands) Wait(ctx context.Context) error { return c.pause(ctx, c.heard()) }

// Hold keeps the turn until the function it answers is called, for a replica
// that is busy with its own part.
func (t *Turn) Hold() (release func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); t.c.keep(ctx, t.ID) }()
	return func() { cancel(); <-done }
}

// keep renews the lease of command id until ctx ends.
func (c *Commands) keep(ctx context.Context, id string) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(commandLease / 6):
		}
		_ = c.renew(id) // tried again
	}
}

// renew answers ErrTurnLost when the lease ended.
func (c *Commands) renew(id string) error {
	return c.db.Do(func(ctx context.Context, q Conn) error { return renew(ctx, q, id) })
}

func renew(ctx context.Context, q Conn, id string) error {
	tag, err := q.Exec(ctx, `UPDATE commands SET expires = clock_timestamp() + $2::interval WHERE id = $1 AND finished IS NULL AND expires > clock_timestamp()`, id, commandLease)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrTurnLost
	}
	return err
}

// Ask has the replica with id do the command and answers what it answered,
// null when that was lost as the database went away, or
// ErrGone, ErrNotTaken or ErrNoAnswer when it did not. The database going
// away is waited out for a while.
func (t *Turn) Ask(ctx context.Context, id string) (json.RawMessage, error) {
	c := t.c
	asked := time.Now()
	for { // the same row, however often
		err := c.db.Tx(func(ctx context.Context, tx pgx.Tx) error {
			if err := renew(ctx, tx, t.ID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO command_replicas (command, replica, state) VALUES ($1, $2, 'asked') ON CONFLICT DO NOTHING`, t.ID, id); err != nil {
				return err
			}
			return Note(ctx, tx, commandsNote, "")
		})
		if err == nil {
			break
		}
		if !errors.Is(err, ErrUnavailable) || time.Since(asked) > c.o.TakeWithin || c.pause(ctx, nil) != nil {
			return nil, err
		}
	}
	asked = time.Now()
	taken := false
	for {
		news := c.heard()
		var state string
		var alive bool
		var answer json.RawMessage
		_ = c.renew(t.ID) // Ask fails when the turn is lost, for the next replica
		err := c.db.Do(func(ctx context.Context, q Conn) error {
			return q.QueryRow(ctx, `SELECT a.state, coalesce(a.answer, 'null'), coalesce(c.stopped IS NULL AND c.seen > now() - $3::interval, false)
				FROM command_replicas a LEFT JOIN replicas c ON c.id = a.replica WHERE a.command = $1 AND a.replica = $2`, t.ID, id, AliveFor).Scan(&state, &answer, &alive)
		})
		waited := time.Since(asked)
		switch {
		case err == nil && state == "answered":
			return answer, nil
		case err == nil && state == "taken":
			taken = true
		}
		why := err
		switch {
		case err == nil && !alive:
			why = ErrGone
		case waited > c.o.DoWithin:
			why = ErrNoAnswer
		case !taken && waited > c.o.TakeWithin:
			why = ErrNotTaken
		case errors.Is(err, pgx.ErrNoRows): // deleted by someone
			return nil, ErrNotTaken
		default:
			why = nil
		}
		if why != nil {
			dropped, derr := c.drop(t.ID, id, taken)
			if derr != nil || dropped {
				if derr != nil {
					why = derr // so whether it does it is not known
				}
				return nil, why
			}
			continue // it took it, or answered, just now
		}
		if err := c.pause(ctx, news); err != nil {
			_, _ = c.drop(t.ID, id, taken)
			return nil, err
		}
	}
}

// drop stops waiting for a replica: one that did not take the command can't
// any more, and an answer of one that did no longer counts.
func (c *Commands) drop(command, id string, taken bool) (dropped bool, err error) {
	state := "asked"
	if taken {
		state = "taken"
	}
	err = c.db.Do(func(ctx context.Context, q Conn) error {
		tag, err := q.Exec(ctx, `UPDATE command_replicas SET state = 'dropped' WHERE command = $1 AND replica = $2 AND state = $3`, command, id, state)
		dropped = err == nil && tag.RowsAffected() > 0
		return err
	})
	return dropped, err
}

// End gives the turn to the next. One that can't be given ends by itself.
func (t *Turn) End() {
	_ = t.c.db.Do(func(ctx context.Context, q Conn) error {
		if _, err := q.Exec(ctx, `UPDATE commands SET finished = clock_timestamp() WHERE id = $1`, t.ID); err != nil {
			return err
		}
		return Note(ctx, q, commandsNote, "")
	})
}

// Run does what other replicas ask of this one, one after the other, until
// ctx ends. do answers what the asking replica gets, as JSON. It has to end
// soon after its context does.
func (c *Commands) Run(ctx context.Context, do func(context.Context, Command) any) {
	var cleaned time.Time
	unsure := false // whether a command was taken that this replica does not know of
	for ctx.Err() == nil {
		news := c.heard()
		if time.Since(cleaned) > time.Hour && c.clean() == nil {
			cleaned = time.Now()
		}
		if unsure && c.disown() == nil {
			unsure = false
		}
		cmd, err := c.take()
		if err != nil {
			unsure = true
		}
		if cmd == nil {
			_ = c.pause(ctx, news)
			continue
		}
		c.answer(ctx, cmd.ID, c.do(ctx, *cmd, do))
	}
}

func (c *Commands) take() (*Command, error) {
	var x Command
	err := c.db.Do(func(ctx context.Context, q Conn) error {
		return q.QueryRow(ctx, `UPDATE command_replicas a SET state = 'taken' FROM commands c
			WHERE a.command = c.id AND a.replica = $1 AND a.state = 'asked' AND c.id = (SELECT c.id FROM commands c JOIN command_replicas a ON a.command = c.id
				WHERE a.replica = $1 AND a.state = 'asked' AND c.finished IS NULL AND c.expires > clock_timestamp() LIMIT 1)
			RETURNING c.id, c.kind, c.plugin, c.asked_by, c.asked_on`, c.replicas.ID()).Scan(&x.ID, &x.Kind, &x.Plugin, &x.AskedBy, &x.AskedOn)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &x, nil
}

// do runs f, and keeps the turn of the replica that asked meanwhile.
func (c *Commands) do(ctx context.Context, cmd Command, f func(context.Context, Command) any) any {
	kept, stop := context.WithTimeout(context.Background(), c.o.DoWithin)
	defer stop()
	go c.keep(kept, cmd.ID)
	return f(ctx, cmd)
}

// answer writes a command's answer, also as this replica stops.
func (c *Commands) answer(ctx context.Context, id string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b = []byte("null")
	}
	for end := time.Now().Add(c.o.DoWithin); ; {
		err := c.db.Do(func(ctx context.Context, q Conn) error {
			if _, err := q.Exec(ctx, `UPDATE command_replicas SET state = 'answered', answer = $3 WHERE command = $1 AND replica = $2 AND state = 'taken'`, id, c.replicas.ID(), b); err != nil {
				return err
			}
			return Note(ctx, q, commandsNote, "")
		})
		if err == nil || time.Now().After(end) || c.pause(ctx, nil) != nil {
			return
		}
	}
}

// disown ends what this replica took without hearing of it, as the database
// went away. It has no answer: the replica that asked is told so at once.
func (c *Commands) disown() error {
	return c.db.Do(func(ctx context.Context, q Conn) error {
		_, err := q.Exec(ctx, `UPDATE command_replicas SET state = 'answered' WHERE replica = $1 AND state = 'taken'`, c.replicas.ID())
		return err
	})
}

func (c *Commands) clean() error {
	return c.db.Do(func(ctx context.Context, q Conn) error {
		_, err := q.Exec(ctx, `DELETE FROM commands WHERE created < now() - $1::interval`, commandsKept)
		return err
	})
}
