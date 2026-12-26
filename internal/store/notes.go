package store

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// Notes tell the other replicas that something changed, so they drop what
// they remember of it. Any login of the database can send and hear them, so
// a note holds nothing secret, and hearing a false one is harmless. One can
// be missed: whoever remembers something also forgets it after a while.

// channel is the notification channel of the schema of the connection.
const channel = `current_schema() || '_notes'`

type notes struct {
	mu sync.Mutex
	on map[string][]func(string)
}

// OnNote has f told of each note on topic, those of this replica too. f("")
// means that some may have been missed. f must be quick.
func (d *DB) OnNote(topic string, f func(value string)) {
	d.notes.mu.Lock()
	defer d.notes.mu.Unlock()
	if d.notes.on == nil {
		d.notes.on = map[string][]func(string){}
	}
	d.notes.on[topic] = append(d.notes.on[topic], f)
}

func (n *notes) heard(topic, value string) {
	n.mu.Lock()
	fs := n.on[topic]
	n.mu.Unlock()
	for _, f := range fs {
		f(value)
	}
}

func (n *notes) missed() {
	n.mu.Lock()
	var fs []func(string)
	for _, t := range n.on {
		fs = append(fs, t...)
	}
	n.mu.Unlock()
	for _, f := range fs {
		f("")
	}
}

// Note tells every replica value on topic, once c's transaction is committed.
func Note(ctx context.Context, c Conn, topic, value string) error {
	_, err := c.Exec(ctx, `SELECT pg_notify(`+channel+`, $1)`, topic+":"+value)
	return err
}

// listen hands out notes until ctx ends, on a connection of its own.
func (d *DB) listen(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-d.ready:
	}
	for ctx.Err() == nil {
		err := d.hear(ctx)
		if ctx.Err() != nil {
			return
		}
		d.stats.listening.Set(0)
		d.log.Debug("not hearing of other replicas' changes for now", "error", wrap(err))
		select {
		case <-ctx.Done():
		case <-time.After(retryEvery):
		}
	}
}

func (d *DB) hear(ctx context.Context) error {
	cctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	c, err := pgx.ConnectConfig(cctx, d.pool.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		c.Close(cctx)
	}()
	var ch string
	if err := c.QueryRow(cctx, `SELECT `+channel).Scan(&ch); err != nil {
		return err
	}
	if _, err := c.Exec(cctx, `LISTEN `+pgx.Identifier{ch}.Sanitize()); err != nil {
		return err
	}
	d.stats.listening.Set(1)
	d.notes.missed()
	for {
		// A connection can die without a word: ask now and then.
		wctx, cancel := context.WithTimeout(ctx, pingEvery)
		n, err := c.WaitForNotification(wctx)
		quiet := wctx.Err() != nil && ctx.Err() == nil
		cancel()
		switch {
		case err == nil:
			topic, value, _ := strings.Cut(n.Payload, ":")
			d.notes.heard(topic, value)
		case quiet && !c.IsClosed():
			pctx, cancel := context.WithTimeout(ctx, callTimeout)
			err := c.Ping(pctx)
			cancel()
			if err != nil {
				return err
			}
		default:
			return err
		}
	}
}
