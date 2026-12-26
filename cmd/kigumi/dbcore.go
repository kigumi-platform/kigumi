package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/core"
	"kigumi.sadman.xyz/kigumi/internal/database"
	"kigumi.sadman.xyz/kigumi/internal/naming"
	"kigumi.sadman.xyz/kigumi/internal/session"
	"kigumi.sadman.xyz/kigumi/internal/store"
)

// Core keeps records too: who signed in and what they chose, in
// sessions.json or, with a database setting, in a schema of its own. The
// sign-ins themselves and what replicas share are not moved: they end.
//
// Its part of an export is a coreHead, a line for each person, and a
// coreEnd.

const coreFormat = 1

type coreHead struct {
	Format int `json:"kigumiCore"`
}

type coreEnd struct {
	End    bool  `json:"end"`
	People int64 `json:"people"`
}

var errCoreHasRecords = errors.New("core has records already: --replace deletes them first")

func sessionsFile(cfg *config.Config) string {
	return filepath.Join(cfg.Server.DataDir, naming.ReservedPluginName, "sessions.json")
}

func openCore(ctx context.Context, cfg *config.Config) (*pgxpool.Pool, error) {
	d := cfg.Database
	if d == nil {
		return nil, errors.New("kigumi.yml has no database setting")
	}
	a, err := database.New(d.URL, d.RolePrefix, d.KeyFile)
	if err != nil {
		return nil, err
	}
	return store.Open(ctx, a.URL(naming.ReservedPluginName))
}

// coreDB answers for core what a plugin's program answers for itself.
func coreDB(ctx context.Context, cfg *config.Config, verb string) (dbAnswer, error) {
	if cfg.Database == nil {
		us, err := session.ReadPeople(sessionsFile(cfg))
		if err != nil {
			return dbAnswer{}, err
		}
		a := dbAnswer{Engine: "file", State: "current"}
		if len(us) == 0 {
			a.State = "empty"
		}
		return a, nil
	}
	pool, err := openCore(ctx, cfg)
	if err != nil {
		return dbAnswer{}, err
	}
	defer pool.Close()
	a := dbAnswer{Engine: "postgres"}
	if verb == "migrate" {
		if a.Applied, err = store.Migrate(ctx, pool, true); err != nil {
			return a, err
		}
	}
	if a.Version, a.Latest, err = store.Version(ctx, pool); err != nil {
		return a, err
	}
	switch {
	case a.Version == 0:
		a.State = "empty"
	case a.Version < a.Latest:
		a.State, a.Message = "pending", "run kigumi db migrate"
	case a.Version > a.Latest:
		a.State = "newer"
	default:
		a.State = "current"
	}
	return a, nil
}

// readPeople are the people core knows: in the database, or with file in
// sessions.json.
func readPeople(ctx context.Context, cfg *config.Config, file bool) (us []session.User, schema int, err error) {
	if file {
		us, err = session.ReadPeople(sessionsFile(cfg))
		return us, 0, err
	}
	pool, err := openCore(ctx, cfg)
	if err != nil {
		return nil, 0, err
	}
	defer pool.Close()
	if schema, _, err = store.Version(ctx, pool); err != nil || schema < store.PeopleVersion {
		return nil, schema, err
	}
	us, err = session.People(ctx, pool)
	return us, schema, err
}

func engineOf(file bool) string {
	if file {
		return "file"
	}
	return "postgres"
}

func exportCore(ctx context.Context, cfg *config.Config, w io.Writer) (dbAnswer, error) {
	file := cfg.Database == nil
	us, schema, err := readPeople(ctx, cfg, file)
	if err != nil {
		return dbAnswer{}, err
	}
	e := json.NewEncoder(w)
	err = e.Encode(coreHead{coreFormat})
	for _, u := range us {
		err = errors.Join(err, e.Encode(u))
	}
	err = errors.Join(err, e.Encode(coreEnd{true, int64(len(us))}))
	a := dbAnswer{Engine: engineOf(file), State: "exported", Version: schema, Records: int64(len(us))}
	if len(us) == 0 {
		a.State = "empty"
	}
	return a, err
}

func importCore(ctx context.Context, cfg *config.Config, r io.Reader, replace bool) (dbAnswer, error) {
	in := json.NewDecoder(bufio.NewReader(r))
	var head coreHead
	if err := in.Decode(&head); err != nil || head.Format < 1 {
		return dbAnswer{}, errors.New("these are not core's records")
	}
	if head.Format > coreFormat {
		return dbAnswer{}, errors.New("a newer kigumi exported them: import them with that version")
	}
	var us []session.User
	for {
		var line struct {
			session.User
			coreEnd
		}
		if err := in.Decode(&line); err != nil {
			return dbAnswer{}, errors.New("the records of core are cut off or damaged")
		}
		if line.End {
			if line.People != int64(len(us)) {
				return dbAnswer{}, errors.New("the records of core are not complete")
			}
			break
		}
		if line.Identity.Subject == "" {
			return dbAnswer{}, errors.New("the records of core are damaged")
		}
		us = append(us, line.User)
	}
	return putPeople(ctx, cfg, cfg.Database == nil, us, "", replace)
}

// putPeople writes us, and with from what that sessions.json has, all or
// nothing.
func putPeople(ctx context.Context, cfg *config.Config, file bool, us []session.User, from string, replace bool) (dbAnswer, error) {
	a := dbAnswer{Engine: engineOf(file), State: "imported", Records: int64(len(us))}
	if file {
		unlock, err := core.LockDataDir(cfg.Server.DataDir, 0)
		if errors.Is(err, core.ErrInUse) {
			err = errors.New("kigumi is running: stop it first")
		}
		if err != nil {
			return a, err
		}
		defer unlock()
		path := sessionsFile(cfg)
		old, err := session.ReadPeople(path)
		if err != nil {
			return a, err
		}
		if len(old) > 0 && !replace {
			return a, errCoreHasRecords
		}
		return a, session.WritePeople(path, us)
	}
	pool, err := openCore(ctx, cfg)
	if err != nil {
		return a, err
	}
	defer pool.Close()
	if a.Applied, err = store.Migrate(ctx, pool, true); err != nil {
		return a, err
	}
	if a.Version, a.Latest, err = store.Version(ctx, pool); err != nil {
		return a, err
	}
	return a, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE people IN EXCLUSIVE MODE`); err != nil {
			return err
		}
		var alive, some bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM replicas WHERE stopped IS NULL AND seen > now() - $1::interval), EXISTS (SELECT FROM people)`, store.AliveFor).Scan(&alive, &some); err != nil {
			return err
		}
		switch {
		case alive:
			return fmt.Errorf("kigumi is running, or was until %v ago: stop every replica first", store.AliveFor)
		case some && !replace:
			return errCoreHasRecords
		}
		if some {
			if _, err := tx.Exec(ctx, `DELETE FROM people`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM sessions`); err != nil { // of the people before
				return err
			}
		}
		if from != "" {
			return session.ImportFile(ctx, tx, from)
		}
		return session.PutPeople(ctx, tx, us)
	})
}

// copyCore moves core's records to the database, with the sign-ins of
// sessions.json so nobody has to sign in again, or back.
func copyCore(ctx context.Context, cfg *config.Config, to string, replace bool) (dbAnswer, error) {
	back := to == "sqlite"
	us, _, err := readPeople(ctx, cfg, !back)
	if err != nil {
		return dbAnswer{}, err
	}
	if len(us) == 0 {
		return dbAnswer{Engine: engineOf(!back), State: "empty"}, nil
	}
	from := ""
	if !back {
		from = sessionsFile(cfg)
	}
	a, err := putPeople(ctx, cfg, back, us, from, replace)
	a.State = "copied"
	return a, err
}
