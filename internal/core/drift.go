package core

import (
	"encoding/json"
	"reflect"
	"slices"

	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// manifestDrift lists how the running plugin's manifest differs from the
// copy kigumi.yml names (plugins[].manifest), which kigumi validate and
// kigumi schema check the config against: nil when they agree.
func manifestDrift(running, copied *manifest.Manifest) []string {
	var out []string
	if running.Version != copied.Version {
		out = append(out, "version "+running.Version+", the copy has "+copied.Version)
	}
	for _, f := range []struct {
		name     string
		run, cpy []string
	}{{"provides", running.Provides, copied.Provides}, {"requires", running.Requires, copied.Requires}, {"optional", running.Optional, copied.Optional}} {
		if !sameSet(f.run, f.cpy) {
			out = append(out, f.name+" differ")
		}
	}
	if !sameJSON(running.ConfigSchema, copied.ConfigSchema) {
		out = append(out, "configSchema differs")
	}
	return out
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

// sameJSON compares two decoded documents as JSON, so that YAML's and
// JSON's number and map types do not count as differences.
func sameJSON(a, b any) bool {
	norm := func(v any) any {
		raw, err := json.Marshal(v)
		if err != nil {
			return v
		}
		var out any
		_ = json.Unmarshal(raw, &out)
		return out
	}
	return reflect.DeepEqual(norm(a), norm(b))
}
