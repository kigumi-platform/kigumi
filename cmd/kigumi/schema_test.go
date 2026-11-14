package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

// pluginRules returns the plugins whose config the schema checks, by name,
// with the property names of each config.
func pluginRules(t *testing.T, out []byte) map[string][]string {
	t.Helper()
	var doc struct {
		Properties struct {
			Plugins struct {
				Items struct {
					AllOf []struct {
						If struct {
							Properties struct{ Name struct{ Const string } }
						}
						Then struct {
							Properties struct {
								Config struct{ Properties map[string]any }
							}
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("%v: %.300s", err, out)
	}
	rules := map[string][]string{}
	for _, r := range doc.Properties.Plugins.Items.AllOf {
		var props []string
		for p := range r.Then.Properties.Config.Properties {
			props = append(props, p)
		}
		rules[r.If.Properties.Name.Const] = props
	}
	return rules
}

func TestSchema(t *testing.T) {
	schema := "configSchema:\n  type: object\n  properties:\n    n: {type: integer}\n"
	ext := "  - name: ext\n    url: http://ext:1\n    token: t\n"
	for _, tt := range []struct {
		name, cfg  string
		manifests  map[string]string
		code       int
		rules      map[string][]string
		wantStderr string
	}{
		{"managed plugin's plugin.yml", "plugins:\n  - name: a\n    run: ./a/a\n", map[string]string{"a": mf("a", schema)}, 0, map[string][]string{"a": {"n"}}, ""},
		{"under the configured name", "plugins:\n  - name: other\n    run: ./a/a\n", map[string]string{"a": mf("a", schema)}, 0, map[string][]string{"other": {"n"}}, ""},
		{"no plugin.yml is a note", "plugins:\n  - name: a\n    run: ./a/a\n", map[string]string{"a": ""}, 0, map[string][]string{}, "note: no plugin.yml for a"},
		{"external without a manifest is a note", "plugins:\n" + ext, nil, 0, map[string][]string{}, "note: no manifest for ext"},
		{"external manifest", "plugins:\n" + ext + "    manifest: ./ext/plugin.yml\n", map[string]string{"ext": mf("ext", schema)}, 0, map[string][]string{"ext": {"n"}}, ""},
		{"external manifest missing", "plugins:\n" + ext + "    manifest: ./nope.yml\n", nil, 1, nil, "plugin ext:"},
		{"no configSchema", "plugins:\n  - name: a\n    run: ./a/a\n", map[string]string{"a": mf("a", "")}, 0, map[string][]string{}, ""},
		// ${VAR}s are left as they are: the schema needs none set.
		{"unset variables", "server:\n  listen: ${NOPE}\nplugins:\n  - name: a\n    run: ./a/a\n", map[string]string{"a": mf("a", schema)}, 0, map[string][]string{"a": {"n"}}, ""},
		{"not YAML", "plugins: [\n", nil, 1, nil, "parse config"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := writeProject(t, tt.cfg, tt.manifests)
			var stdout, stderr bytes.Buffer
			code := run([]string{"schema", "--config", path}, &stdout, &stderr)
			if code != tt.code || !strings.Contains(stderr.String(), tt.wantStderr) {
				t.Fatalf("exit %d, want %d; stderr %q, want %q", code, tt.code, stderr.String(), tt.wantStderr)
			}
			if tt.rules == nil {
				return
			}
			got := pluginRules(t, stdout.Bytes())
			if len(got) != len(tt.rules) {
				t.Errorf("rules for %v, want %v", got, tt.rules)
			}
			for name, props := range tt.rules {
				if strings.Join(got[name], ",") != strings.Join(props, ",") {
					t.Errorf("%s config properties %v, want %v", name, got[name], props)
				}
			}
		})
	}
}

// Without --config, kigumi.yml in the working directory is used when it
// exists, and the schema of kigumi.yml alone otherwise.
func TestSchemaDefaultConfig(t *testing.T) {
	t.Chdir(t.TempDir())
	var stdout, stderr bytes.Buffer
	if code := run([]string{"schema"}, &stdout, &stderr); code != 0 || stderr.Len() > 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), `"plugins"`) || len(pluginRules(t, stdout.Bytes())) != 0 {
		t.Errorf("schema without a config: %.300s", stdout.String())
	}

	path := writeProject(t, "plugins:\n  - name: a\n    run: ./a/a\n", map[string]string{"a": mf("a", "configSchema:\n  type: object\n  properties:\n    n: {type: integer}\n")})
	t.Chdir(filepath.Dir(path))
	stdout.Reset()
	if code := run([]string{"schema"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if got := pluginRules(t, stdout.Bytes()); len(got["a"]) != 1 {
		t.Errorf("kigumi.yml not used: %v", got)
	}

	if code := run([]string{"schema", "-c", filepath.Join(t.TempDir(), "nope.yml")}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "read config") {
		t.Errorf("missing config: exit %d: %s", code, stderr.String())
	}
	if code := run([]string{"schema", "extra"}, &stdout, &stderr); code != 2 {
		t.Errorf("an argument: exit %d", code)
	}
}
