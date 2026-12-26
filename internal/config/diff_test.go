package config

import (
	"reflect"
	"slices"
	"testing"
)

func TestLiveSettings(t *testing.T) {
	typ := reflect.TypeFor[Config]()
	for i := range typ.NumField() {
		name := yamlName(typ.Field(i))
		if name != "" && slices.Contains(Live, name) == slices.Contains(NeedsRestart, name) {
			t.Errorf("%s must be in one of Live and NeedsRestart: does a reload apply it?", name)
		}
	}
}

func TestDiff(t *testing.T) {
	parse := func(body string) *Config {
		t.Helper()
		c, err := Parse([]byte("apiVersion: kigumi/v1\n"+body), t.TempDir(), func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatal(err)
		}
		c.Server.DataDir, c.Audit.Dir = "", "" // under the test's own directory
		return c
	}
	a := parse("plugins:\n  - {name: p, url: http://p, token: t, config: {a: [1, {b: 2}]}}\n")
	b := parse("\n\nserver: {listen: \":9\"}\ntimezone: Asia/Tokyo\nplugins:\n  - {name: p, url: http://p, token: t2, config: {a: [1, {b: 3}]}, telemetry: {metrics: {enabled: false}}}\n")
	if d := Diff(a.Plugins[0], b.Plugins[0]); !reflect.DeepEqual(d, []string{"token", "telemetry", "config"}) {
		t.Errorf("plugin diff = %v", d)
	}
	if d := Diff(a.Plugins[0], parse("\n\n\nplugins:\n  - {name: p, url: http://p, token: t, config: {a: [1, {b: 2}]}}\n").Plugins[0]); len(d) != 0 {
		t.Errorf("another line is another setting: %v", d)
	}
	used := a.WithLive(b)
	if used.Server.Listen == ":9" || used.Timezone == "Asia/Tokyo" || used.Plugins[0].Token != "t2" || used.Hash != b.Hash {
		t.Errorf("WithLive took a setting that needs a restart, or left a live one: %+v", used)
	}
	d := Diff(*used, *b)
	if !slices.Contains(d, "server.listen") || !slices.Contains(d, "timezone") || slices.Contains(d, "plugins") {
		t.Errorf("waiting for a restart = %v", d)
	}
}
