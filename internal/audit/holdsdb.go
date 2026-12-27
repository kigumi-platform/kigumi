package audit

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"kigumi.sadman.xyz/kigumi/internal/store"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// With a database the holds are there, for the logs of all replicas. Each
// replica still writes them to its holds.json as it reads them, so they
// outlive the database and a core that goes on without one. What only the
// file has is added to the database at the start.

// noHolds is the holds of a core that has not opened its database yet.
type noHolds struct{}

func (noHolds) read() ([]audit.Hold, time.Time, error) {
	return nil, time.Time{}, store.ErrUnavailable
}

func (noHolds) change(func([]audit.Hold) ([]audit.Hold, error)) error { return store.ErrUnavailable }

// Wait has the holds not be readable until Share: call it when core has a
// database, before anything reads them.
func (h *Holds) Wait() { h.setStore(noHolds{}) }

// Share keeps the holds in db from now on. Call it before db.Run.
func (h *Holds) Share(db *store.DB) {
	db.First(func(ctx context.Context, tx pgx.Tx) error {
		for _, x := range h.file.all() {
			if err := putHold(ctx, tx, x, `DO NOTHING`); err != nil {
				return err
			}
		}
		return nil
	})
	h.setStore(&dbHolds{db: db, file: h.file, log: h.warn})
}

type dbHolds struct {
	db   *store.DB
	file *fileHolds
	log  func(error)
}

func putHold(ctx context.Context, q store.Conn, x audit.Hold, conflict string) error {
	b, err := json.Marshal(x)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO legal_holds (id, created, hold) VALUES ($1, $2, $3::text::jsonb) ON CONFLICT (id) `+conflict, x.ID, x.Created, string(b))
	return err
}

// readHolds answers the holds in the order they were placed, and the
// database's time: replicas' clocks may differ.
func readHolds(ctx context.Context, q store.Conn) (out []audit.Hold, at time.Time, err error) {
	if err := q.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		return nil, at, err
	}
	rows, err := q.Query(ctx, `SELECT hold FROM legal_holds ORDER BY created, id`)
	if err != nil {
		return nil, at, err
	}
	out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (x audit.Hold, err error) {
		var b []byte
		if err = r.Scan(&b); err == nil {
			err = json.Unmarshal(b, &x)
		}
		return x, err
	})
	return out, at, err
}

func (d *dbHolds) read() (out []audit.Hold, at time.Time, err error) {
	err = d.db.Do(func(ctx context.Context, q store.Conn) error {
		out, at, err = readHolds(ctx, q)
		return err
	})
	if err != nil {
		return nil, time.Time{}, err
	}
	d.keep(out)
	return out, at, nil
}

// keep writes holds to the file when it has others.
func (d *dbHolds) keep(holds []audit.Hold) {
	if err := d.file.keep(holds); err != nil {
		d.log(err)
	}
}

func (d *dbHolds) change(f func([]audit.Hold) ([]audit.Hold, error)) error {
	var next []audit.Hold
	err := d.db.Tx(func(ctx context.Context, tx pgx.Tx) error {
		// One change at a time, over all replicas.
		if _, err := tx.Exec(ctx, `LOCK TABLE legal_holds IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return err
		}
		was, _, err := readHolds(ctx, tx)
		if err != nil {
			return err
		}
		if next, err = f(slices.Clone(was)); err != nil {
			return err
		}
		for i, x := range next {
			if i < len(was) && reflect.DeepEqual(was[i], x) {
				continue
			}
			if err := putHold(ctx, tx, x, `DO UPDATE SET hold = excluded.hold`); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		d.keep(next)
	}
	return err
}
