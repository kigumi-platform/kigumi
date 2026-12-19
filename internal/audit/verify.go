package audit

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// Report is what Verify found.
type Report struct {
	// Chains are the emitters' chains read, by emitter/instance.
	Chains map[string]*ChainReport
	// Problems are what is wrong, each naming the file and line.
	Problems []string
}

// ChainReport is one emitter's chain.
type ChainReport struct {
	Events int `json:"events"`
	// First and Last are the seqs read; First above 1 means the files
	// before it were not read, such as removed after their retention.
	First uint64 `json:"first"`
	Last  uint64 `json:"last"`
	// Checkpoints are the checkpoints whose signature was checked.
	Checkpoints int `json:"checkpoints"`
	// Unsigned are the events after the last checkpoint: nothing signs
	// them yet, so their removal would go unseen.
	Unsigned int `json:"unsigned"`
	// PrunedTo, when First is above 1, is First-1 when a core.audit.prune
	// event read says the events up to it were deleted after their
	// retention, and their last hash is the first event's prevHash.
	PrunedTo uint64 `json:"prunedTo,omitempty"`

	firstPrev string // the first event's prevHash
}

// RequireWhole makes a problem of every chain that starts after seq 1
// without a prune event explaining it: for a whole log, as core keeps it,
// where events are only ever missing at the start because retention
// deleted them. Files exported for a time span start where they start.
func (r *Report) RequireWhole() {
	for name, c := range r.Chains {
		if c.First > 1 && c.PrunedTo == 0 {
			r.Problems = append(r.Problems, fmt.Sprintf("%s: the events before seq %d are missing, and no core.audit.prune event in the log says they were deleted after their retention", name, c.First))
		}
	}
	slices.Sort(r.Problems)
}

// OK reports whether nothing is wrong.
func (r *Report) OK() bool { return len(r.Problems) == 0 }

// Files lists the log files under path: a file, an instance's directory or
// an audit directory of instances' directories, each instance's oldest
// first.
func Files(path string) ([]string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return []string{path}, nil
	}
	files, err := segments(path)
	if err != nil || len(files) > 0 {
		return files, err
	}
	dirs, err := os.ReadDir(path)
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		if d.IsDir() && d.Name() != keysDir {
			f, err := segments(filepath.Join(path, d.Name()))
			if err != nil {
				return nil, err
			}
			files = append(files, f...)
		}
	}
	return files, nil
}

// PublicKeys reads the public keys an audit directory keeps, by id.
func PublicKeys(dir string) (map[string]ed25519.PublicKey, error) {
	names, err := filepath.Glob(filepath.Join(dir, keysDir, "*.pem"))
	if err != nil {
		return nil, err
	}
	out := map[string]ed25519.PublicKey{}
	for _, n := range names {
		pub, err := ReadPublicKey(n)
		if err != nil {
			return nil, err
		}
		out[KeyID(pub)] = pub
	}
	return out, nil
}

// Verify reads files, in order, and checks every event: its shape, its
// place in its emitter's chain and, for a checkpoint, its signature by one
// of keys over the events before it.
func Verify(files []string, keys map[string]ed25519.PublicKey) (*Report, error) {
	r := &Report{Chains: map[string]*ChainReport{}}
	var chain audit.Chain
	type head struct {
		seq  uint64
		hash string
	}
	heads := map[string]head{}
	err := readLines(files, func(file string, line int, raw []byte) error {
		at := fmt.Sprintf("%s:%d", file, line)
		problem := func(format string, args ...any) {
			r.Problems = append(r.Problems, at+": "+fmt.Sprintf(format, args...))
		}
		// A copy kept as OCSF holds each event whole.
		if kept, ok := audit.FromOCSF(raw); ok {
			raw = kept
		}
		if err := audit.Validate(raw); err != nil {
			problem("not an audit event: %v", err)
		}
		if err := chain.Add(raw); err != nil {
			problem("%v", err)
		}
		var e audit.Event
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil // reported above
		}
		key := e.Emitter.Name + "/" + e.Emitter.Instance
		c := r.Chains[key]
		if c == nil {
			c = &ChainReport{First: e.Emitter.Seq, firstPrev: e.PrevHash}
			r.Chains[key] = c
		}
		if e.Type == pruneType && c.First > 1 {
			to, _ := e.Data["toSeq"].(float64)
			last, _ := e.Data["lastHash"].(string)
			if uint64(to) == c.First-1 && last == c.firstPrev {
				c.PrunedTo = c.First - 1
			}
		}
		c.Events++
		c.Last = e.Emitter.Seq
		c.Unsigned++
		before := heads[key]
		heads[key] = head{e.Emitter.Seq, e.Hash}
		if e.Type != checkpointType {
			return nil
		}
		seq, _ := e.Data["seq"].(float64)
		hash, _ := e.Data["hash"].(string)
		kid, _ := e.Data["keyId"].(string)
		sig64, _ := e.Data["signature"].(string)
		// The first event read may be a checkpoint whose events were
		// not read, such as removed after their retention.
		if c.Events > 1 {
			switch {
			case uint64(seq) != before.seq:
				problem("checkpoint signs seq %d, but the event before it is seq %d", uint64(seq), before.seq)
			case hash != before.hash:
				problem("checkpoint signs a hash the event before it does not have: the events before it were changed")
			}
		}
		pub, ok := keys[kid]
		if !ok {
			problem("checkpoint signed with key %s, which is not among the public keys given", kid)
			return nil
		}
		sig, err := base64.StdEncoding.DecodeString(sig64)
		if err != nil || !ed25519.Verify(pub, CheckpointMessage(e.Emitter.Name, e.Emitter.Instance, uint64(seq), hash), sig) {
			problem("checkpoint signature does not match: the events before it were changed, or it was")
			return nil
		}
		c.Checkpoints++
		c.Unsigned = 0
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(r.Problems)
	return r, nil
}
