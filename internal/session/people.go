package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
)

// ReadPeople is what the sessions.json at path knows of people, by name;
// none when there is no file.
func ReadPeople(path string) ([]User, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var out []User
	for _, k := range slices.Sorted(maps.Keys(f.Users)) {
		out = append(out, *f.Users[k])
	}
	return out, nil
}

// WritePeople makes us all the sessions.json at path knows, with no
// session: core must not run.
func WritePeople(path string, us []User) error {
	s := &File{path: path, byHash: map[string]*Session{}, users: map[string]*User{}}
	for _, u := range us {
		s.users[u.Identity.Subject] = &u
	}
	return s.writeLocked()
}
