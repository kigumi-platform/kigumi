package server

import (
	"encoding/json"
	"testing"

	"kigumi.sadman.xyz/kigumi/internal/identity"
)

// A permission answer's revision changes with what core itself decides by,
// and core makes none up.
func TestNarrowedRevision(t *testing.T) {
	narrow := func(body string, reg permissionSet) (revision string, allow bool) {
		b, _, ok := narrowResults([]byte(body), &identity.Identity{}, []checkName{{Permission: "a.read"}}, reg)
		var out struct {
			Results  []struct{ Allow bool }
			Revision string
			Reads    []string
		}
		if !ok || json.Unmarshal(b, &out) != nil || len(out.Reads) != 1 {
			t.Fatalf("%v %s", ok, b)
		}
		return out.Revision, out.Results[0].Allow
	}
	const body = `{"results":[{"allow":true,"reason":"r"}],"revision":"x","reads":["spec.owner"]}`
	one, allow := narrow(body, permissionSet{"a.read": nil})
	if !allow || one == "" || one == "x" {
		t.Errorf("%q %v", one, allow)
	}
	if again, _ := narrow(body, permissionSet{"a.read": nil}); again != one {
		t.Error("the same permissions name another revision")
	}
	if gone, allow := narrow(body, permissionSet{"b.read": nil}); allow || gone == one {
		t.Error("a permission no longer declared keeps the revision")
	}
	if none, _ := narrow(`{"results":[{"allow":true,"reason":"r"}],"reads":["a"]}`, permissionSet{"a.read": nil}); none != "" {
		t.Errorf("made up %q", none)
	}
}
