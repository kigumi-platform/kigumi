package config

import (
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

const okPlugin = "plugins:\n  - name: a\n    run: ./a\n"

func TestLoadExample(t *testing.T) {
	t.Setenv("SCAFFOLDER_TOKEN", "s3cret")
	path := filepath.Join("testdata", "example.yml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs("testdata")
	if cfg.Dir != abs {
		t.Errorf("Dir = %q, want %q", cfg.Dir, abs)
	}
	if cfg.Server.Listen != ":8080" || cfg.Server.BaseURL != "https://idp.example.com" {
		t.Errorf("server = %+v", cfg.Server)
	}
	if len(cfg.Plugins) != 3 {
		t.Fatalf("plugins = %d", len(cfg.Plugins))
	}
	p0, p1 := cfg.Plugins[0], cfg.Plugins[1]
	if p0.Name != "catalog-fs" || p0.Mount != "/catalog" || p0.Run != filepath.Join(abs, "plugins/catalog-fs") {
		t.Errorf("p0 = %+v", p0)
	}
	if p0.Config["root"] != "./services" {
		t.Errorf("p0 config = %v", p0.Config)
	}
	if p1.URL != "http://scaffolder:8080" || p1.Token != "s3cret" || !reflect.DeepEqual(p1.Requires, []string{"catalog.v1"}) {
		t.Errorf("p1 = %+v", p1)
	}
	if p0.Line != 8 || p1.Line != 14 {
		t.Errorf("lines = %d, %d", p0.Line, p1.Line)
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yml")); err == nil {
		t.Fatal("want error")
	}
}

func TestLoadRelativePath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "k.yml"), []byte("apiVersion: kigumi/v1\n"+okPlugin), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, _ := os.Getwd()
	defer os.Chdir(wd)
	os.Chdir(dir)
	cfg, err := Load("k.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(cfg.Dir) || !filepath.IsAbs(cfg.Plugins[0].Run) {
		t.Errorf("not absolute: %q %q", cfg.Dir, cfg.Plugins[0].Run)
	}
}

func TestDefaults(t *testing.T) {
	tests := []struct {
		name, server, listen, baseURL string
	}{
		{"none", "", ":8080", "http://localhost:8080"},
		{"listen only", "server:\n  listen: 127.0.0.1:9000\n", "127.0.0.1:9000", "http://localhost:9000"},
		{"explicit", "server:\n  listen: :1\n  baseUrl: https://x.test\n", ":1", "https://x.test"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("apiVersion: kigumi/v1\n"+tc.server+okPlugin), "/d", env(nil))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Server.Listen != tc.listen || cfg.Server.BaseURL != tc.baseURL {
				t.Errorf("got %+v", cfg.Server)
			}
		})
	}
}

func TestInternalURL(t *testing.T) {
	tests := []struct {
		listen, want string
	}{
		{":8080", "http://127.0.0.1:8080"},
		{"0.0.0.0:9", "http://127.0.0.1:9"},
		{"[::]:9", "http://[::1]:9"},
		{"127.0.0.1:7", "http://127.0.0.1:7"},
		{"10.1.2.3:7", "http://10.1.2.3:7"},
		{"[::1]:7", "http://[::1]:7"},
		{"localhost:7", "http://localhost:7"},
	}
	for _, tc := range tests {
		t.Run(tc.listen, func(t *testing.T) {
			// baseUrl is public and must never leak into the internal URL.
			s := Server{Listen: tc.listen, BaseURL: "https://idp.example.com"}
			if got := s.InternalURL(); got != tc.want {
				t.Errorf("InternalURL() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInternalURLFor(t *testing.T) {
	tests := []struct {
		name string
		addr net.Addr
		want string
	}{
		{"port 0 is not special", &net.TCPAddr{IP: net.IPv4zero, Port: 43211}, "http://127.0.0.1:43211"},
		{"0.0.0.0", &net.TCPAddr{IP: net.IPv4zero, Port: 8080}, "http://127.0.0.1:8080"},
		{"[::]", &net.TCPAddr{IP: net.IPv6unspecified, Port: 8080}, "http://[::1]:8080"},
		{"nil ip", &net.TCPAddr{Port: 8080}, "http://127.0.0.1:8080"},
		{"specific ip", &net.TCPAddr{IP: net.ParseIP("10.1.2.3"), Port: 8080}, "http://10.1.2.3:8080"},
		{"loopback v6", &net.TCPAddr{IP: net.IPv6loopback, Port: 8080}, "http://[::1]:8080"},
		{"zone escaped", &net.TCPAddr{IP: net.ParseIP("fe80::1"), Port: 8080, Zone: "eth0"}, "http://[fe80::1%25eth0]:8080"},
		{"not tcp", &net.UnixAddr{Name: "/x", Net: "unix"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := InternalURLFor(tc.addr); got != tc.want {
				t.Errorf("InternalURLFor() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInternalURLForBoundListener(t *testing.T) {
	ln, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	got := InternalURLFor(ln.Addr())
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	if got != "http://127.0.0.1:"+port && got != "http://[::1]:"+port {
		t.Errorf("InternalURLFor(%v) = %q", ln.Addr(), got)
	}
}

func TestAuthGuestRemoved(t *testing.T) {
	for _, v := range []string{"true", "false"} {
		src := "apiVersion: kigumi/v1\nauth:\n  users: auth\n  guest: " + v + "\n" + okPlugin
		_, err := Parse([]byte(src), "/d", env(nil))
		assertErrContains(t, err, "line 4: auth.guest: auth.guest was removed", "install the auth-guest plugin")
	}
}

func TestAuthUnknownKeys(t *testing.T) {
	src := "apiVersion: kigumi/v1\nauth:\n  gest: true\n" + okPlugin
	_, err := Parse([]byte(src), "/d", env(nil))
	assertErrContains(t, err, "line 3: auth.gest: unknown key")
}

func TestInsecureRejected(t *testing.T) {
	_, err := Parse([]byte("apiVersion: kigumi/v1\nserver:\n  insecure: true\n"+okPlugin), "/d", env(nil))
	assertErrContains(t, err, "line 3: server.insecure: unknown key")
}

func TestDevUserRejected(t *testing.T) {
	_, err := Parse([]byte("apiVersion: kigumi/v1\nserver:\n  devUser: bob\n"+okPlugin), "/d", env(nil))
	if err == nil || !strings.Contains(err.Error(), "server.devUser: unknown key") {
		t.Fatalf("got %v", err)
	}
}

func TestRunPath(t *testing.T) {
	cfg, err := Parse([]byte("apiVersion: kigumi/v1\nplugins:\n  - name: a\n    run: ./bin/a\n  - name: b\n    run: /opt/b\n"), "/etc/k", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Plugins[0].Run; got != "/etc/k/bin/a" {
		t.Errorf("relative run = %q", got)
	}
	if got := cfg.Plugins[1].Run; got != "/opt/b" {
		t.Errorf("absolute run = %q", got)
	}
}

func TestEnvExpansion(t *testing.T) {
	src := `apiVersion: kigumi/v1
plugins:
  - name: a
    url: ${BASE}/x
    token: $LITERAL
    config:
      nested:
        list: [one, "${V}"]
      key: "${V}-${BASE}"
`
	cfg, err := Parse([]byte(src), "/d", env(map[string]string{"V": "v", "BASE": "http://h"}))
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Plugins[0]
	if p.URL != "http://h/x" || p.Token != "$LITERAL" {
		t.Errorf("p = %+v", p)
	}
	want := map[string]any{
		"nested": map[string]any{"list": []any{"one", "v"}},
		"key":    "v-http://h",
	}
	if !reflect.DeepEqual(p.Config, want) {
		t.Errorf("config = %#v", p.Config)
	}
}

func TestEnvUnset(t *testing.T) {
	src := "apiVersion: kigumi/v1\nplugins:\n  - name: a\n    run: ./a\n    config:\n      k: ${MISSING}\n"
	_, err := Parse([]byte(src), "/d", env(nil))
	assertErrContains(t, err, "line 6", "MISSING")
}

func TestDecodeTypeErrorKeepsOtherErrors(t *testing.T) {
	tests := []struct {
		name, src string
		want      []string
	}{
		{"type error and unknown key", "apiVersion: kigumi/v1\nbogus: 1\npermissions:\n  pluginAccess: maybe\n" + okPlugin,
			[]string{"line 2: bogus: unknown key", "line 4: cannot unmarshal"}},
		{"type error and unset variable", "apiVersion: kigumi/v1\npermissions:\n  pluginAccess: maybe\nplugins:\n  - name: a\n    run: ./a\n    config:\n      k: ${MISSING}\n",
			[]string{"line 3: cannot unmarshal", "line 8", "MISSING"}},
		{"env expansion in a bool field", "apiVersion: kigumi/v1\npermissions:\n  pluginAccess: ${G}\n" + okPlugin,
			[]string{"line 3: cannot unmarshal"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.src), "/d", env(map[string]string{"G": "true"}))
			assertErrContains(t, err, tc.want...)
		})
	}
}

func TestMalformedYAML(t *testing.T) {
	_, err := Parse([]byte("apiVersion: [\n"), "/d", env(nil))
	if err == nil {
		t.Fatal("want error")
	}
	if _, ok := err.(Errors); ok {
		t.Errorf("malformed YAML should return the wrapped yaml error, got %T", err)
	}
}

func TestUnknownKeys(t *testing.T) {
	src := "apiVersion: kigumi/v1\nbogus: 1\nserver:\n  lissten: :1\nplugins:\n  - name: a\n    run: ./a\n    mounts: /x\n"
	_, err := Parse([]byte(src), "/d", env(nil))
	assertErrContains(t, err,
		"line 2: bogus: unknown key",
		"line 4: server.lissten: unknown key",
		"line 8: plugins[0].mounts: unknown key")
}

func TestValidation(t *testing.T) {
	hdr := "apiVersion: kigumi/v1\n"
	tests := []struct {
		name, src string
		want      []string
	}{
		{"bad apiVersion", "apiVersion: kigumi/v2\n" + okPlugin, []string{"line 1: apiVersion:"}},
		{"missing apiVersion", okPlugin, []string{"apiVersion:"}},
		{"no plugins", hdr + "plugins: []\n", []string{"plugins:"}},
		{"plugins absent", hdr, []string{"plugins:"}},
		{"name required", hdr + "plugins:\n  - run: ./a\n", []string{"line 3: plugins[0].name:"}},
		{"name regex", hdr + "plugins:\n  - name: Bad_Name\n    run: ./a\n", []string{"plugins[0].name:"}},
		{"name reserved", hdr + "plugins:\n  - name: kigumi\n    run: ./a\n", []string{`line 3: plugins[0].name: "kigumi" is reserved`}},
		{"name unique", hdr + "plugins:\n  - name: a\n    run: ./a\n  - name: a\n    run: ./b\n", []string{"line 5: plugins[1].name: duplicate"}},
		{"neither run nor url", hdr + "plugins:\n  - name: a\n", []string{"plugins[0]:", "run"}},
		{"both run and url", hdr + "plugins:\n  - name: a\n    run: ./a\n    url: http://x\n", []string{"plugins[0]:", "run"}},
		{"url scheme", hdr + "plugins:\n  - name: a\n    url: ftp://x\n", []string{"plugins[0].url:"}},
		{"url without host", hdr + "plugins:\n  - name: a\n    url: http://\n    token: t\n", []string{"plugins[0].url:"}},
		{"url unparsable", hdr + "plugins:\n  - name: a\n    url: \"://x\"\n", []string{"plugins[0].url:"}},
		{"url without token", hdr + "plugins:\n  - name: a\n    url: http://x\n", []string{"line 3: plugins[0].token: token or tokenFile is required for external plugins"}},
		{"delegation mode", hdr + "permissions:\n  delegation: some\n" + okPlugin, []string{"permissions.delegation: must be all or declared"}},
		{"token and tokenFile", hdr + "plugins:\n  - name: a\n    url: http://x\n    token: t\n    tokenFile: t.txt\n", []string{"plugins[0].tokenFile: not with token"}},
		{"tokenFile managed", hdr + "plugins:\n  - name: a\n    run: ./a\n    tokenFile: t.txt\n", []string{"plugins[0].tokenFile: tokenFile is only allowed with url"}},
		{"delegation bad", hdr + "plugins:\n  - name: a\n    run: ./a\n    delegation: {Catalog: [x]}\n", []string{`plugins[0].delegation: "Catalog" is not a capability`, `plugins[0].delegation.Catalog: "x" is not a permission`}},
		{"token with run", hdr + "plugins:\n  - name: a\n    run: ./a\n    token: t\n", []string{"plugins[0].token:"}},
		{"mount no slash", hdr + "plugins:\n  - name: a\n    run: ./a\n    mount: x\n", []string{"plugins[0].mount:"}},
		{"mount root", hdr + "plugins:\n  - name: a\n    run: ./a\n    mount: /\n", []string{"plugins[0].mount:"}},
		{"mount trailing", hdr + "plugins:\n  - name: a\n    run: ./a\n    mount: /x/\n", []string{"plugins[0].mount:"}},
		{"mount reserved api", hdr + "plugins:\n  - name: a\n    run: ./a\n    mount: /api\n", []string{"plugins[0].mount:", "reserved"}},
		{"mount under reserved", hdr + "plugins:\n  - name: a\n    run: ./a\n    mount: /_kigumi/x\n", []string{"plugins[0].mount:", "reserved"}},
		{"mount under cap route", hdr + "plugins:\n  - name: a\n    run: ./a\n    mount: /_cap\n", []string{"plugins[0].mount:", "reserved"}},
		{"mount unique", hdr + "plugins:\n  - name: a\n    run: ./a\n    mount: /x\n  - name: b\n    run: ./b\n    mount: /x\n", []string{"line 8: plugins[1].mount:"}},
		{"requires regex", hdr + "plugins:\n  - name: a\n    run: ./a\n    requires: [catalog]\n", []string{"plugins[0].requires[0]:"}},
		{"metrics maxSeries", hdr + "plugins:\n  - name: a\n    run: ./a\n    telemetry: {metrics: {maxSeries: 100001}}\n", []string{`plugins[0].telemetry.metrics.maxSeries: must be 1 to 100000, got 100001`}},
		{"metrics unknown key", hdr + "plugins:\n  - name: a\n    run: ./a\n    telemetry: {metrics: {limit: 5}}\n", []string{`plugins[0].telemetry.metrics.limit`}},
		{"browser ratio", hdr + "telemetry: {browser: {sampleRatio: 2}}\n" + okPlugin, []string{"telemetry.browser.sampleRatio: must be 0 to 1, got 2"}},
		{"browser endpoint", hdr + "telemetry: {browser: {endpoint: \"ftp://x\"}}\n" + okPlugin, []string{"telemetry.browser.endpoint:"}},
		{"browser unknown key", hdr + "telemetry: {browser: {respectGPC: false}}\n" + okPlugin, []string{"telemetry.browser.respectGPC"}},
		{"tracing external", hdr + "plugins:\n  - name: a\n    url: http://a\n    telemetry: {tracing: {enabled: false}}\n", []string{`plugins[0].telemetry.tracing: is for managed plugins (run)`}},
		{"tracing ratio", hdr + "plugins:\n  - name: a\n    run: ./a\n    telemetry: {tracing: {sampleRatio: 2}}\n", []string{`plugins[0].telemetry.tracing.sampleRatio: must be 0 to 1, got 2`}},
		{"env external", hdr + "plugins:\n  - name: a\n    url: http://a\n    env: {X: y}\n", []string{`plugins[0].env: is for managed plugins (run)`}},
		{"env name", hdr + "plugins:\n  - name: a\n    run: ./a\n    env: {lower: y}\n", []string{`plugins[0].env.lower: must be a variable name`}},
		{"env core's", hdr + "plugins:\n  - name: a\n    run: ./a\n    env: {KIGUMI_TOKEN: y}\n", []string{`plugins[0].env.KIGUMI_TOKEN: is core's to set`}},
		{"service account not one", hdr + "plugins:\n  - name: a\n    run: ./a\n    serviceAccount: user:default/alice\n", []string{`plugins[0].serviceAccount: must name a service account, such as deploy-bot or serviceaccount:default/deploy-bot: "user:default/alice" is not a service account in the default namespace`}},
		{"service account namespace", hdr + "plugins:\n  - name: a\n    run: ./a\n    serviceAccount: serviceaccount:team/bot\n", []string{`plugins[0].serviceAccount: must name a service account, such as deploy-bot or serviceaccount:default/deploy-bot: "serviceaccount:team/bot" is not a service account in the default namespace`}},
		{"service account malformed", hdr + "plugins:\n  - name: a\n    run: ./a\n    serviceAccount: Bad Name\n", []string{`plugins[0].serviceAccount: must name a service account, such as deploy-bot or serviceaccount:default/deploy-bot: invalid entity ref "Bad Name": bad name "bad name"`}},
		{"isolation value", hdr + "plugins:\n  - name: a\n    run: ./a\n    isolation: none\n", []string{`plugins[0].isolation: must be kit, frame or native, got "none"`}},
		{"nav unknown key", hdr + "plugins:\n  - name: a\n    run: ./a\n    nav: {title: A}\n", []string{"plugins[0].nav.title:"}},
		{"log moved", hdr + "log: {level: debug}\nplugins:\n  - name: a\n    run: ./a\n", []string{"log: moved to telemetry.log"}},
		{"metrics moved", hdr + "server: {metrics: {listen: 127.0.0.1:9100}}\nplugins:\n  - name: a\n    run: ./a\n", []string{"server.metrics: moved to telemetry.metrics"}},
		{"plugin log moved", hdr + "plugins:\n  - name: a\n    run: ./a\n    log: {level: debug}\n", []string{"plugins[0].log: moved to plugins[].telemetry.log"}},
		{"log level", hdr + "telemetry: {log: {level: verbose}}\nplugins:\n  - name: a\n    run: ./a\n", []string{"telemetry.log.level: must be debug, info, warn or error"}},
		{"log format", hdr + "telemetry: {log: {format: xml}}\nplugins:\n  - name: a\n    run: ./a\n", []string{"telemetry.log.format: must be json or text"}},
		{"log key", hdr + "telemetry: {log: {color: true}}\nplugins:\n  - name: a\n    run: ./a\n", []string{"log.color"}},
		{"plugin log level", hdr + "plugins:\n  - name: a\n    run: ./a\n    telemetry: {log: {level: loud}}\n", []string{"plugins[0].telemetry.log.level: must be debug"}},
		{"plugin log key", hdr + "plugins:\n  - name: a\n    run: ./a\n    telemetry: {log: {format: text}}\n", []string{"plugins[0].telemetry.log.format"}},
		{"plugin log external", hdr + "plugins:\n  - name: a\n    url: http://a\n    token: t\n    telemetry: {log: {level: debug}}\n", []string{"plugins[0].telemetry.log: is for managed plugins"}},
		{"nav hidden and label", hdr + "plugins:\n  - name: a\n    run: ./a\n    nav: {hidden: true, label: A}\n", []string{"plugins[0].nav: hidden leaves the entry out"}},
		{"nav label spaces", hdr + "plugins:\n  - name: a\n    run: ./a\n    nav: {label: \" A\"}\n", []string{"plugins[0].nav.label:"}},
		{"nav label long", hdr + "plugins:\n  - name: a\n    run: ./a\n    nav: {label: " + strings.Repeat("x", 41) + "}\n", []string{"plugins[0].nav.label: must be at most 40"}},
		{"nav icon", hdr + "plugins:\n  - name: a\n    run: ./a\n    nav: {icon: Book}\n", []string{"plugins[0].nav.icon:"}},
		{"title spaces", hdr + "plugins:\n  - name: a\n    run: ./a\n    title: \"A \"\n", []string{"plugins[0].title: must be at most 60"}},
		{"title long", hdr + "plugins:\n  - name: a\n    run: ./a\n    title: " + strings.Repeat("é", 61) + "\n", []string{"plugins[0].title: must be at most 60"}},
		{"listen invalid", hdr + "server:\n  listen: nope\n" + okPlugin, []string{"line 3: server.listen:"}},
		{"audit sinks", hdr + "audit:\n  sinks:\n    - plugin: nope\n    - maxDelay: 10s\n      batchWait: 20m\n    - plugin: a\n      maxDelay: 5m\n      batchWait: 5m\n    - plugin: a\n" + okPlugin,
			[]string{"audit.sinks[0].plugin: nope is not one of plugins", "audit.sinks[1].plugin: names the plugin", "audit.sinks[1].maxDelay: must be a duration from 1m", "audit.sinks[1].batchWait: must be a duration up to 15m",
				"audit.sinks[2].batchWait: must be shorter than maxDelay", "audit.sinks[3].plugin: a is named twice"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse([]byte(tc.src), "/d", env(nil))
			assertErrContains(t, err, tc.want...)
		})
	}
}

func TestNav(t *testing.T) {
	src := "apiVersion: kigumi/v1\nplugins:\n  - name: a\n    run: ./a\n  - name: b\n    run: ./b\n    nav: {label: Runbooks, icon: book, order: 25}\n  - name: c\n    run: ./c\n    nav: {hidden: true}\n"
	c, err := Parse([]byte(src), "/d", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if n := c.Plugins[1].Nav; c.Plugins[0].Nav != nil || n == nil || n.Label != "Runbooks" || n.Icon != "book" || n.Order == nil || *n.Order != 25 || n.Hidden {
		t.Errorf("nav %+v %+v", c.Plugins[0].Nav, c.Plugins[1].Nav)
	}
	if n := c.Plugins[2].Nav; n == nil || !n.Hidden || n.Order != nil {
		t.Errorf("hidden %+v", n)
	}
}

func TestLog(t *testing.T) {
	c, err := Parse([]byte("apiVersion: kigumi/v1\nplugins:\n  - name: a\n    run: ./a\n"), "/d", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Telemetry.Log.Level != "info" || c.Telemetry.Log.Format != "json" || c.PluginLogLevel(c.Plugins[0]) != "info" {
		t.Errorf("defaults %+v", c.Telemetry.Log)
	}
	c, err = Parse([]byte("apiVersion: kigumi/v1\ntelemetry: {log: {level: warn, format: text}}\nplugins:\n  - name: a\n    run: ./a\n  - name: b\n    run: ./b\n    telemetry: {log: {level: debug}}\n"), "/d", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Telemetry.Log.Format != "text" || c.PluginLogLevel(c.Plugins[0]) != "warn" || c.PluginLogLevel(c.Plugins[1]) != "debug" {
		t.Errorf("set %+v", c.Telemetry.Log)
	}
	if LogLevel("debug") != slog.LevelDebug || LogLevel("error") != slog.LevelError || LogLevel("info") != slog.LevelInfo {
		t.Errorf("levels")
	}
}

func TestIsolation(t *testing.T) {
	src := "apiVersion: kigumi/v1\nplugins:\n  - name: a\n    run: ./a\n  - name: b\n    run: ./b\n    isolation: native\n"
	c, err := Parse([]byte(src), "/d", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Plugins[0].Isolation != "kit" || c.Plugins[1].Isolation != "native" {
		t.Errorf("isolation %q %q", c.Plugins[0].Isolation, c.Plugins[1].Isolation)
	}
}

// A plugin's service account is written by name or ref, and known by its
// full ref.
func TestServiceAccounts(t *testing.T) {
	src := "apiVersion: kigumi/v1\nplugins:\n  - name: a\n    run: ./a\n    serviceAccount: deploy-bot\n  - name: b\n    run: ./b\n    serviceAccount: serviceaccount:default/reader\n  - name: c\n    run: ./c\n"
	c, err := Parse([]byte(src), "/d", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"a": "serviceaccount:default/deploy-bot", "b": "serviceaccount:default/reader"}
	if got := c.ServiceAccounts(); !maps.Equal(got, want) {
		t.Errorf("service accounts %v", got)
	}
}

func TestMountSimilarPrefixAllowed(t *testing.T) {
	src := "apiVersion: kigumi/v1\nplugins:\n  - name: a\n    run: ./a\n    mount: /apix\n"
	if _, err := Parse([]byte(src), "/d", env(nil)); err != nil {
		t.Fatal(err)
	}
}

func TestCollectsAllErrors(t *testing.T) {
	src := "apiVersion: nope\nplugins:\n  - name: BAD\n    run: ./a\n    token: t\n"
	_, err := Parse([]byte(src), "/d", env(nil))
	errs, ok := err.(Errors)
	if !ok {
		t.Fatalf("got %T", err)
	}
	if len(errs) != 3 {
		t.Errorf("got %d errors: %v", len(errs), err)
	}
}

func TestErrorsFormat(t *testing.T) {
	e := Errors{{Path: "a", Line: 1, Msg: "x"}, {Path: "b.c", Line: 22, Msg: "y"}, {Line: 3, Msg: "z"}}
	if got, want := e.Error(), "line 1: a: x\nline 22: b.c: y\nline 3: z"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func assertErrContains(t *testing.T, err error, subs ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want error containing %q, got nil", subs)
	}
	for _, s := range subs {
		if !strings.Contains(err.Error(), s) {
			t.Errorf("error %q missing %q", err.Error(), s)
		}
	}
}

func TestDataDir(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"default", okPlugin, "/etc/kg/data"},
		{"relative", "server:\n  dataDir: state\n" + okPlugin, "/etc/kg/state"},
		{"absolute", "server:\n  dataDir: /var/lib/kg\n" + okPlugin, "/var/lib/kg"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("apiVersion: kigumi/v1\n"+tc.yaml), "/etc/kg", env(nil))
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Server.DataDir != tc.want {
				t.Errorf("DataDir = %q, want %q", cfg.Server.DataDir, tc.want)
			}
		})
	}
}

func TestAuthUsers(t *testing.T) {
	tests := []struct {
		name, auth, want, wantErr string
	}{
		{name: "default", want: "auth"},
		{name: "auth", auth: "auth:\n  users: auth\n", want: "auth"},
		{name: "catalog", auth: "auth:\n  users: catalog\n", want: "catalog"},
		{name: "other", auth: "auth:\n  users: ldap\n", wantErr: "line 3: auth.users: must be auth or catalog"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("apiVersion: kigumi/v1\n"+tc.auth+okPlugin), "/d", env(nil))
			if tc.wantErr != "" {
				assertErrContains(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Auth.Users != tc.want {
				t.Errorf("users = %q, want %q", cfg.Auth.Users, tc.want)
			}
		})
	}
}

func TestAuthCredentials(t *testing.T) {
	tests := []struct {
		name, auth, wantErr string
		maxIdle, refresh    time.Duration
	}{
		{name: "default", maxIdle: 720 * time.Hour, refresh: time.Hour},
		{name: "set", auth: "auth:\n  credentials: {ownerMaxIdle: 168h, ownerRefresh: 10m}\n", maxIdle: 168 * time.Hour, refresh: 10 * time.Minute},
		{name: "never", auth: "auth:\n  credentials: {ownerMaxIdle: \"0\"}\n", refresh: time.Hour},
		{name: "short idle", auth: "auth:\n  credentials: {ownerMaxIdle: 30m}\n", wantErr: "auth.credentials.ownerMaxIdle: must be 0 (never) or a Go duration of at least 1h"},
		{name: "short refresh", auth: "auth:\n  credentials: {ownerRefresh: 10s}\n", wantErr: "auth.credentials.ownerRefresh: must be a Go duration of at least 1m"},
		{name: "refresh past idle", auth: "auth:\n  credentials: {ownerMaxIdle: 2h, ownerRefresh: 3h}\n", wantErr: "auth.credentials.ownerRefresh: must not be longer than ownerMaxIdle"},
		{name: "unknown key", auth: "auth:\n  credentials: {maxIdle: 2h}\n", wantErr: "auth.credentials.maxIdle"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("apiVersion: kigumi/v1\n"+tc.auth+okPlugin), "/d", env(nil))
			if tc.wantErr != "" {
				assertErrContains(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if maxIdle, refresh := cfg.Auth.Credentials.Durations(); maxIdle != tc.maxIdle || refresh != tc.refresh {
				t.Errorf("got %v %v, want %v %v", maxIdle, refresh, tc.maxIdle, tc.refresh)
			}
		})
	}
}

func TestContractCheck(t *testing.T) {
	tests := []struct {
		name, server, want, wantErr string
	}{
		{name: "default", want: "off"},
		{name: "warn", server: "server:\n  contractCheck: warn\n", want: "warn"},
		{name: "enforce", server: "server:\n  contractCheck: enforce\n", want: "enforce"},
		{name: "other", server: "server:\n  contractCheck: strict\n", wantErr: "server.contractCheck: must be off, warn or enforce"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("apiVersion: kigumi/v1\n"+tc.server+okPlugin), "/d", env(nil))
			if tc.wantErr != "" {
				assertErrContains(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Server.ContractCheck != tc.want {
				t.Errorf("contractCheck = %q, want %q", cfg.Server.ContractCheck, tc.want)
			}
		})
	}
}

func TestTracing(t *testing.T) {
	tests := []struct {
		name, telemetry, wantErr string
		ratio                    float64
	}{
		{name: "default", ratio: 1},
		{name: "set", telemetry: "telemetry:\n  tracing: {endpoint: https://otel:4318/base, sampleRatio: 0, trustIncoming: true}\n", ratio: 0},
		{name: "not a url", telemetry: "telemetry:\n  tracing: {endpoint: otel:4318}\n", wantErr: "telemetry.tracing.endpoint: must be the collector's http(s) base URL"},
		{name: "credentials", telemetry: "telemetry:\n  tracing: {endpoint: 'http://u:p@otel:4318'}\n", wantErr: "telemetry.tracing.endpoint"},
		{name: "query", telemetry: "telemetry:\n  tracing: {endpoint: 'http://otel:4318?x=1'}\n", wantErr: "telemetry.tracing.endpoint"},
		{name: "ratio", telemetry: "telemetry:\n  tracing: {sampleRatio: 1.5}\n", wantErr: "telemetry.tracing.sampleRatio: must be 0 to 1"},
		{name: "negative", telemetry: "telemetry:\n  tracing: {sampleRatio: -0.1}\n", wantErr: "telemetry.tracing.sampleRatio"},
		{name: "unknown", telemetry: "telemetry:\n  tracing: {headers: x}\n", wantErr: "telemetry.tracing.headers: unknown key"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("apiVersion: kigumi/v1\n"+tc.telemetry+okPlugin), "/d", env(nil))
			if tc.wantErr != "" {
				assertErrContains(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if r := cfg.Telemetry.Tracing.Ratio(); r != tc.ratio {
				t.Errorf("ratio %v, want %v", r, tc.ratio)
			}
		})
	}
}

func TestRateLimit(t *testing.T) {
	tests := []struct {
		name, server, wantErr string
		user, anon            [2]int // perMinute, burst
	}{
		{name: "default", user: [2]int{1200, 300}, anon: [2]int{300, 75}},
		{name: "set", server: "server:\n  rateLimit:\n    user: {perMinute: 60, burst: 5}\n    anonymous: {perMinute: 30}\n", user: [2]int{60, 5}, anon: [2]int{30, 8}},
		{name: "off", server: "server:\n  rateLimit:\n    user: {perMinute: 0}\n    anonymous: {perMinute: 0}\n"},
		{name: "negative", server: "server:\n  rateLimit:\n    user: {perMinute: -1}\n", wantErr: "server.rateLimit.user.perMinute: must be 0 (no limit) to 1000000"},
		{name: "burst", server: "server:\n  rateLimit:\n    anonymous: {perMinute: 10, burst: 100001}\n", wantErr: "server.rateLimit.anonymous.burst: must be 1 to 100000"},
		{name: "unknown key", server: "server:\n  rateLimit:\n    user: {perSecond: 1}\n", wantErr: "server.rateLimit.user.perSecond"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("apiVersion: kigumi/v1\n"+tc.server+okPlugin), "/d", env(nil))
			if tc.wantErr != "" {
				assertErrContains(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			n, b := cfg.Server.RateLimit.User.Rate()
			an, ab := cfg.Server.RateLimit.Anonymous.Rate()
			if [2]int{n, b} != tc.user || [2]int{an, ab} != tc.anon {
				t.Errorf("user %d/%d anonymous %d/%d", n, b, an, ab)
			}
		})
	}
}

func TestTrustedProxies(t *testing.T) {
	cfg, err := Parse([]byte("apiVersion: kigumi/v1\nserver:\n  trustedProxies: [10.0.0.0/8, 192.168.1.7, '::ffff:172.16.0.0/108', 'fd00::1/64']\n"+okPlugin), "/d", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(cfg.Server.Proxies()); got != "[10.0.0.0/8 192.168.1.7/32 172.16.0.0/12 fd00::/64]" {
		t.Errorf("proxies %s", got)
	}
	_, err = Parse([]byte("apiVersion: kigumi/v1\nserver:\n  trustedProxies: [10.0.0.0/8, proxy.local]\n"+okPlugin), "/d", env(nil))
	assertErrContains(t, err, `server.trustedProxies[1]: want an address or CIDR range, such as 10.0.0.0/8, got "proxy.local"`)
}

func TestPermissionsPluginAccess(t *testing.T) {
	tests := []struct {
		name, perm, wantErr string
		// want is whether the check runs without and with a provider.
		want     [2]bool
		required bool
	}{
		{name: "default", want: [2]bool{false, true}},
		{name: "false", perm: "permissions:\n  pluginAccess: false\n"},
		{name: "true", perm: "permissions:\n  pluginAccess: true\n", want: [2]bool{true, true}},
		{name: "required", perm: "permissions:\n  required: true\n", want: [2]bool{false, true}, required: true},
		{name: "unknown key", perm: "permissions:\n  plugin: true\n", wantErr: "line 3: permissions.plugin: unknown key"},
		{name: "not a bool", perm: "permissions:\n  pluginAccess: maybe\n", wantErr: "line 3"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("apiVersion: kigumi/v1\n"+tc.perm+okPlugin), "/d", env(nil))
			if tc.wantErr != "" {
				assertErrContains(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			p := cfg.Permissions
			if got := [2]bool{p.PluginAccessOn(false), p.PluginAccessOn(true)}; got != tc.want || p.Required != tc.required {
				t.Errorf("pluginAccess = %v, required = %v; want %v, %v", got, p.Required, tc.want, tc.required)
			}
			if p.ProviderProblem(true) != "" {
				t.Errorf("problem with a provider: %s", p.ProviderProblem(true))
			}
			wantProblem := tc.required || tc.want[0]
			if got := p.ProviderProblem(false); (got != "") != wantProblem {
				t.Errorf("problem without a provider: %q", got)
			}
		})
	}
}

func TestPickers(t *testing.T) {
	src := `apiVersion: kigumi/v1
plugins:
  - name: catalog
    run: ./catalog
pickers:
  user: {source: catalog/entity, params: {kind: User}}
  owner:
    source: catalog/entity
    params:
      kind: [User, Group]
      lifecycle: "production, experimental"
`
	c, err := Parse([]byte(src), "/d", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Pickers["user"]; p.Source != "catalog/entity" || !reflect.DeepEqual(p.Params["kind"], PickerValues{"User"}) || p.Line != 6 {
		t.Errorf("user %+v", p)
	}
	if p := c.Pickers["owner"]; !reflect.DeepEqual(p.Params["kind"], PickerValues{"User", "Group"}) || !reflect.DeepEqual(p.Params["lifecycle"], PickerValues{"production", "experimental"}) {
		t.Errorf("owner %+v", p)
	}
}

func TestPickerErrors(t *testing.T) {
	head := "apiVersion: kigumi/v1\nplugins:\n  - name: catalog\n    run: ./catalog\npickers:\n"
	for body, want := range map[string]string{
		"  user: {params: {kind: User}}\n":                            "pickers.user.source: source is required",
		"  user: {source: entity}\n":                                  "pickers.user.source: must be <plugin>/<id>",
		"  user: {source: github/repos}\n":                            `no plugin named "github" is configured`,
		"  User: {source: catalog/entity}\n":                          "pickers.User: a picker name must match",
		"  user: {source: catalog/entity, color: red}\n":              "pickers.user.color: unknown key",
		"  user: {source: catalog/entity, params: {q: a}}\n":          "pickers.user.params.q: q is set by the page",
		"  user: {source: catalog/entity, params: {Kind: a}}\n":       "pickers.user.params.Kind: a parameter name must match",
		"  user: {source: catalog/entity, params: {kind: []}}\n":      "pickers.user.params.kind: must have 1 to 50 values",
		"  user: {source: catalog/entity, params: {kind: 'a,,b'}}\n":  "values must not be empty",
		"  user: {source: catalog/entity, params: {kind: ['a,b']}}\n": "must not contain a comma",
		"  user: {source: catalog/entity, params: {kind: {a: b}}}\n":  "must be a string or a list of strings",
	} {
		_, err := Parse([]byte(head+body), "/d", env(nil))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", body, err, want)
		}
	}
}

func TestLogFiles(t *testing.T) {
	tests := []struct {
		name, log, wantErr string
		check              func(*testing.T, Log)
	}{
		{name: "default", check: func(t *testing.T, l Log) {
			if l.File != (LogFile{Format: LogJSON, Schema: SchemaOTel}) || l.Access != (AccessLog{Mode: AccessAll}) || l.Schema != SchemaOTel {
				t.Errorf("%+v", l)
			}
		}},
		{name: "set", log: "telemetry:\n  log:\n    schema: ecs\n    file: {path: logs/k.log, format: text, schema: ecs, maxSize: 100MB}\n    access: {mode: errors, file: /var/log/a.log}\n", check: func(t *testing.T, l Log) {
			if l.File.Path != "/d/logs/k.log" || l.File.MaxSizeBytes() != 100<<20 || l.File.MaxFiles != 10 || l.Access.File != "/var/log/a.log" || l.File.Schema != SchemaECS || l.Schema != SchemaECS {
				t.Errorf("%+v", l)
			}
		}},
		{name: "sizes", log: "telemetry:\n  log:\n    file: {path: k.log, maxSize: 2GiB, maxFiles: 3}\n", check: func(t *testing.T, l Log) {
			if l.File.MaxSizeBytes() != 2<<30 || l.File.MaxFiles != 3 {
				t.Errorf("%+v", l.File)
			}
		}},
		{name: "bad format", log: "telemetry:\n  log:\n    file: {path: k.log, format: ecs}\n", wantErr: "telemetry.log.file.format: must be json or text"},
		{name: "bad schema", log: "telemetry:\n  log:\n    schema: elastic\n", wantErr: "telemetry.log.schema: must be otel or ecs"},
		{name: "bad file schema", log: "telemetry:\n  log:\n    file: {path: k.log, schema: elastic}\n", wantErr: "telemetry.log.file.schema: must be otel or ecs"},
		{name: "bad size", log: "telemetry:\n  log:\n    file: {path: k.log, maxSize: big}\n", wantErr: "telemetry.log.file.maxSize: not a size"},
		{name: "tiny size", log: "telemetry:\n  log:\n    file: {path: k.log, maxSize: 10K}\n", wantErr: "telemetry.log.file.maxSize: must be 1MB to 100GB"},
		{name: "files without size", log: "telemetry:\n  log:\n    file: {path: k.log, maxFiles: 3}\n", wantErr: "telemetry.log.file.maxFiles: needs maxSize"},
		{name: "size without file", log: "telemetry:\n  log:\n    file: {maxSize: 10MB}\n", wantErr: "telemetry.log.file.maxSize: rotates telemetry.log.file.path and telemetry.log.access.file, and neither is set"},
		{name: "same file", log: "telemetry:\n  log:\n    file: {path: k.log}\n    access: {file: k.log}\n", wantErr: "telemetry.log.access.file: must differ from telemetry.log.file.path"},
		{name: "off with file", log: "telemetry:\n  log:\n    access: {mode: off, file: a.log}\n", wantErr: "telemetry.log.access.file: is never written"},
		{name: "bad mode", log: "telemetry:\n  log:\n    access: {mode: some}\n", wantErr: "telemetry.log.access.mode: must be all, errors or off"},
		{name: "unknown key", log: "telemetry:\n  log:\n    file: {pth: k.log}\n", wantErr: "telemetry.log.file.pth"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte("apiVersion: kigumi/v1\n"+tc.log+okPlugin), "/d", env(nil))
			if tc.wantErr != "" {
				assertErrContains(t, err, tc.wantErr)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			tc.check(t, cfg.Telemetry.Log)
		})
	}
}
