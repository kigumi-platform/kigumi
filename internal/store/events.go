package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// EventsNote is the topic of notes that events were added.
const EventsNote = "events"

// EventPage is a part of the event log, in order.
type EventPage struct {
	Epoch string
	Head  int64 // the latest event there is
	Gone  int64 // the latest event that left the window
	// First is the number of Records[0]; the others follow without gaps.
	First   int64
	Records []string
}

const hereSQL = `home = 'event_head'::regclass::oid`

// AppendEvents adds records to the event log, all or none, and answers the
// epoch and the number of the last. After an error they may still be there,
// when the database went away as it answered.
func (d *DB) AppendEvents(records []string) (epoch string, last int64, err error) {
	err = d.Tx(func(ctx context.Context, tx pgx.Tx) error {
		add := func() error {
			return tx.QueryRow(ctx, `UPDATE event_head SET head = head + $1 WHERE `+hereSQL+` RETURNING epoch, head`, len(records)).Scan(&epoch, &last)
		}
		err := add()
		if errors.Is(err, pgx.ErrNoRows) {
			if err = newEpoch(ctx, tx); err == nil {
				err = add()
			}
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO event_log (rv, at, record)
			SELECT $1 + n, clock_timestamp(), r FROM unnest($2::text[]) WITH ORDINALITY AS x (r, n)`, last-int64(len(records)), records); err != nil {
			return err
		}
		return Note(ctx, tx, EventsNote, "")
	})
	return epoch, last, err
}

// newEpoch starts the log afresh, unless another replica just did.
func newEpoch(ctx context.Context, tx pgx.Tx) error {
	var b [6]byte
	_, _ = rand.Read(b[:])
	tag, err := tx.Exec(ctx, `INSERT INTO event_head AS h (epoch, home, head, gone) VALUES ($1, 'event_head'::regclass::oid, 0, 0)
		ON CONFLICT (one) DO UPDATE SET epoch = excluded.epoch, home = excluded.home, head = 0, gone = 0 WHERE h.home <> excluded.home`, hex.EncodeToString(b[:]))
	if err == nil && tag.RowsAffected() > 0 {
		_, err = tx.Exec(ctx, `DELETE FROM event_log`)
	}
	return err
}

// ReadEvents answers up to limit events after number after of epoch, or
// from the start of the window when the log has another epoch.
func (d *DB) ReadEvents(epoch string, after int64, limit int) (EventPage, error) {
	var p EventPage
	read := func(ctx context.Context, q Conn) error {
		p = EventPage{}
		// One statement, so all of it is of one moment.
		rows, err := q.Query(ctx, `SELECT h.epoch, h.head, h.gone, coalesce(l.rv, 0), coalesce(l.record, '')
			FROM (SELECT * FROM event_head WHERE `+hereSQL+`) AS h
			LEFT JOIN LATERAL (SELECT rv, record FROM event_log
				WHERE rv > CASE WHEN h.epoch = $1 THEN $2 ELSE h.gone END ORDER BY rv LIMIT $3) AS l ON true
			ORDER BY l.rv`, epoch, after, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var rv int64
			var r string
			if err := rows.Scan(&p.Epoch, &p.Head, &p.Gone, &rv, &r); err != nil {
				return err
			}
			if rv == 0 {
				continue
			}
			if p.First == 0 {
				p.First = rv
			}
			p.Records = append(p.Records, r)
		}
		return rows.Err()
	}
	err := d.Do(read)
	if err == nil && p.Epoch == "" {
		if err = d.Tx(newEpoch); err == nil {
			err = d.Do(read)
		}
	}
	return p, err
}

// TrimEvents has the events beyond the latest max, and those older than
// keep, leave the window.
func (d *DB) TrimEvents(keep time.Duration, max int) error {
	// First the mark, then the rows: adding events waits for the mark only.
	return d.Do(func(ctx context.Context, q Conn) error {
		var gone int64
		err := q.QueryRow(ctx, `UPDATE event_head SET gone = greatest(gone, least(head, greatest(head - $2,
				coalesce((SELECT rv FROM event_log WHERE at < now() - make_interval(secs => $1) ORDER BY at DESC LIMIT 1), 0))))
			WHERE `+hereSQL+` RETURNING gone`, keep.Seconds(), max).Scan(&gone)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		_, err = q.Exec(ctx, `DELETE FROM event_log WHERE rv <= (SELECT gone FROM event_head WHERE `+hereSQL+`)`)
		return err
	})
}
