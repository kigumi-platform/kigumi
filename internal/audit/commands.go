package audit

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// A command that runs beside core, such as kigumi db export, can't write to
// the log: the chain is core's. It leaves a note in the instance's folder,
// which core makes an event of.

// commandsDir is the notes' folder in an instance's.
const commandsDir = "commands"

// Command is a command that ran on core's machine and changed or read out
// what kigumi keeps, for one plugin.
type Command struct {
	ID     string         `json:"id"`
	Type   string         `json:"type"` // its audit type
	Plugin string         `json:"plugin"`
	Failed bool           `json:"failed,omitempty"`
	Data   map[string]any `json:"data,omitempty"`
}

// CommandNotes is where commands leave their notes for the core whose log
// is dir's instance. It fails when they could not.
func CommandNotes(dir, instance string) (string, error) {
	d := filepath.Join(dir, instance, commandsDir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(d, ".try-*")
	if err != nil {
		return "", err
	}
	return d, errors.Join(f.Close(), os.Remove(f.Name()))
}

// Note leaves c in notes.
func (c Command) Note(notes string) error {
	b, err := json.Marshal(c)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(notes, ".new-*") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), filepath.Join(notes, time.Now().UTC().Format("20060102T150405.000000000")+"-"+c.ID+".json"))
	}
	if err != nil {
		os.Remove(f.Name())
	}
	return err
}

// TakeCommands writes an event with write for each note, oldest first, and
// removes it. One that can't be written stays for the next time.
func TakeCommands(dir, instance string, write func(Record) error) error {
	notes := filepath.Join(dir, instance, commandsDir)
	files, err := os.ReadDir(notes) // by name, so by time
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		path := filepath.Join(notes, f.Name())
		b, err := os.ReadFile(path)
		var c Command
		if err == nil {
			err = json.Unmarshal(b, &c)
		}
		if err == nil {
			r := Record{Type: c.Type, Outcome: "success", Actor: audit.Actor{Type: "system", Sub: "kigumi-cli"},
				Resource: &audit.Resource{Type: "plugin", Name: c.Plugin}, Data: c.Data, CorrelationID: c.ID}
			if c.Failed {
				r.Outcome, r.Reason = "failure", "command_failed"
			}
			err = write(r)
		}
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
