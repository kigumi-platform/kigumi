package audit

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"kigumi.sadman.xyz/kigumi/spec"
)

// crockford is the alphabet of ULIDs.
const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// newULID is a ULID for an event at t: its milliseconds, then 80 random
// bits, so ids sort by time and never repeat.
func newULID(t time.Time) string {
	var b [16]byte
	ms := uint64(t.UnixMilli())
	for i := 5; i >= 0; i-- {
		b[i] = byte(ms)
		ms >>= 8
	}
	_, _ = rand.Read(b[6:]) // never fails on supported platforms
	// Two zero bits ahead of the 128 make 130, 26 whole characters.
	var out [26]byte
	var acc uint64
	bits, n := 2, 0
	for _, x := range b {
		acc = acc<<8 | uint64(x)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out[n] = crockford[(acc>>bits)&31]
			n++
		}
	}
	return string(out[:])
}

var schemas sync.Map // audit type -> *jsonschema.Schema

// checkData returns an error unless data is what t's schema allows: none
// for a type without one.
func checkData(t spec.AuditType, data map[string]any) error {
	if t.Schema == nil {
		if len(data) > 0 {
			return errors.New("the type holds no data")
		}
		return nil
	}
	// A plugin's type may change as it is restarted: the schema is part of
	// the key.
	raw, _ := json.Marshal(t.Schema)
	key := t.Owner + "\x00" + t.Type + "\x00" + string(raw)
	s, ok := schemas.Load(key)
	if !ok {
		doc, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
		if err != nil {
			return err
		}
		c := jsonschema.NewCompiler()
		if err := c.AddResource("urn:kigumi:audit:"+t.Type, doc); err != nil {
			return err
		}
		compiled, err := c.Compile("urn:kigumi:audit:" + t.Type)
		if err != nil {
			return err
		}
		s, _ = schemas.LoadOrStore(key, compiled)
	}
	// Validate the data as JSON reads it, so Go types such as int64 or
	// []string are what an event's reader sees.
	raw, err := json.Marshal(cmpData(data))
	if err != nil {
		return err
	}
	v, err := jsonschema.UnmarshalJSON(strings.NewReader(string(raw)))
	if err != nil {
		return err
	}
	if err := s.(*jsonschema.Schema).Validate(v); err != nil {
		return fmt.Errorf("data: %v", err)
	}
	return nil
}

func cmpData(d map[string]any) map[string]any {
	if d == nil {
		return map[string]any{}
	}
	return d
}
