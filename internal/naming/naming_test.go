package naming

import (
	"strings"
	"testing"
)

func TestPluginName(t *testing.T) {
	tests := []struct {
		in string
		ok bool
	}{
		{"catalog", true},
		{"catalog-fs", true},
		{"a1", true},
		{"", false},
		{"Catalog", false},
		{"1catalog", false},
		{"-x", false},
		{"a_b", false},
		{"a" + strings.Repeat("b", 62), true},
		{"a" + strings.Repeat("b", 63), false},
	}
	for _, tt := range tests {
		if got := PluginName.MatchString(tt.in); got != tt.ok {
			t.Errorf("PluginName(%q) = %v, want %v", tt.in, got, tt.ok)
		}
	}
}

func TestCapability(t *testing.T) {
	tests := []struct {
		in string
		ok bool
	}{
		{"catalog.v1", true},
		{"my-cap.v12", true},
		{"catalog", false},
		{"catalog.v", false},
		{"Catalog.v1", false},
		{"catalog.1", false},
		{".v1", false},
	}
	for _, tt := range tests {
		if got := Capability.MatchString(tt.in); got != tt.ok {
			t.Errorf("Capability(%q) = %v, want %v", tt.in, got, tt.ok)
		}
	}
}

func TestCheckMount(t *testing.T) {
	tests := []struct {
		in      string
		wantMsg string
	}{
		{"/catalog", ""},
		{"/a/b", ""},
		{"/apix", ""},
		{"catalog", "must start with /"},
		{"/", "must not be /"},
		{"/catalog/", "must not end with /"},
		{"/api", "must not be on or under reserved prefix /api"},
		{"/api/x", "must not be on or under reserved prefix /api"},
		{"/_kigumi", "must not be on or under reserved prefix /_kigumi"},
		{"/_kigumi/x", "must not be on or under reserved prefix /_kigumi"},
		{"/_cap", "must not be on or under reserved prefix /_cap"},
		{"/_cap/x", "must not be on or under reserved prefix /_cap"},
		{"/_capx", ""},
	}
	for _, tt := range tests {
		if got := CheckMount(tt.in); got != tt.wantMsg {
			t.Errorf("CheckMount(%q) = %q, want %q", tt.in, got, tt.wantMsg)
		}
	}
}
