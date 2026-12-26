package config

import (
	"reflect"
	"slices"
	"strings"
)

// Live are the top-level settings a running core takes from a changed
// kigumi.yml; the others wait for a restart. TestLiveSettings holds that
// each is in one of the two.
var (
	Live         = []string{"plugins", "pickers", "permissions"}
	NeedsRestart = []string{"apiVersion", "server", "auth", "audit", "telemetry", "timezone", "database"}
)

// WithLive is c with next's live settings: what a running core uses after a
// reload of next. Its hashes are next's, the file as last read.
func (c *Config) WithLive(next *Config) *Config {
	out := *next
	from, to := reflect.ValueOf(c).Elem(), reflect.ValueOf(&out).Elem()
	for i := range from.NumField() {
		if slices.Contains(NeedsRestart, yamlName(from.Type().Field(i))) {
			to.Field(i).Set(from.Field(i))
		}
	}
	return &out
}

// Diff is the paths of the settings that differ between a and b, such as
// server.listen, never their values. A list or a map counts as one setting.
func Diff[T any](a, b T) []string {
	var out []string
	diff(reflect.ValueOf(a), reflect.ValueOf(b), "", &out)
	return out
}

func diff(a, b reflect.Value, path string, out *[]string) {
	if a.Kind() == reflect.Pointer && !a.IsNil() && !b.IsNil() {
		a, b = a.Elem(), b.Elem()
	}
	if a.Kind() != reflect.Struct {
		if !same(a, b) {
			*out = append(*out, path)
		}
		return
	}
	for i := range a.NumField() {
		if name := yamlName(a.Type().Field(i)); name != "" {
			diff(a.Field(i), b.Field(i), strings.TrimPrefix(path+"."+name, "."), out)
		}
	}
}

// same is reflect.DeepEqual without the fields that are not settings, such
// as the line one is on.
func same(a, b reflect.Value) bool {
	switch a.Kind() {
	case reflect.Pointer, reflect.Interface:
		if a.IsNil() || b.IsNil() {
			return a.IsNil() == b.IsNil()
		}
		return a.Elem().Type() == b.Elem().Type() && same(a.Elem(), b.Elem())
	case reflect.Struct:
		for i := range a.NumField() {
			if yamlName(a.Type().Field(i)) != "" && !same(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := range a.Len() {
			if !same(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Map:
		if a.Len() != b.Len() {
			return false
		}
		for _, k := range a.MapKeys() {
			if v := b.MapIndex(k); !v.IsValid() || !same(a.MapIndex(k), v) {
				return false
			}
		}
		return true
	}
	return a.Interface() == b.Interface()
}

// yamlName is f's key in kigumi.yml, "" for a field that is not a setting.
func yamlName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
	if !f.IsExported() || name == "-" {
		return ""
	}
	return name
}
