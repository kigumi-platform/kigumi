package config

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const envFile = "apiVersion: kigumi/v1\n" + okPlugin

// parseEnv parses file with environ's KIGUMI__ variables over it.
func parseEnv(t *testing.T, file string, environ ...string) (*Config, error) {
	t.Helper()
	var data []byte
	if file != "" {
		data = []byte(file)
	}
	return parse(data, t.TempDir(), env(nil), environ)
}

func mustEnv(t *testing.T, file string, environ ...string) *Config {
	t.Helper()
	cfg, err := parseEnv(t, file, environ...)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestEnvSetsKeys(t *testing.T) {
	cfg := mustEnv(t, envFile,
		"KIGUMI__SERVER__BASEURL=https://idp.example.com",
		"KIGUMI__TIMEZONE=Asia/Tokyo",
		"KIGUMI__SERVER__RATE_LIMIT__USER__PER_MINUTE=90",
		"KIGUMI__TELEMETRY__TRACING__ENABLED=TRUE",
		"KIGUMI__TELEMETRY__TRACING__SAMPLE_RATIO=0.25",
		`KIGUMI__SERVER__TRUSTED_PROXIES=["10.0.0.0/8", "192.168.0.1"]`,
	)
	if cfg.Server.BaseURL != "https://idp.example.com" || cfg.Timezone != "Asia/Tokyo" {
		t.Errorf("server = %+v, timezone %q", cfg.Server, cfg.Timezone)
	}
	if *cfg.Server.RateLimit.User.PerMinute != 90 {
		t.Errorf("perMinute = %d", *cfg.Server.RateLimit.User.PerMinute)
	}
	if tr := cfg.Telemetry.Tracing; tr.Enabled == nil || !*tr.Enabled || tr.Ratio() != 0.25 {
		t.Errorf("tracing = %+v", cfg.Telemetry.Tracing)
	}
	if !reflect.DeepEqual(cfg.Server.TrustedProxies, []string{"10.0.0.0/8", "192.168.0.1"}) {
		t.Errorf("trustedProxies = %v", cfg.Server.TrustedProxies)
	}
}

func TestEnvOverFile(t *testing.T) {
	cfg := mustEnv(t, envFile+"server:\n  baseUrl: https://file.example.com\n  listen: :9090\n",
		"KIGUMI__SERVER__BASE_URL=https://env.example.com")
	if cfg.Server.BaseURL != "https://env.example.com" || cfg.Server.Listen != ":9090" {
		t.Errorf("server = %+v", cfg.Server)
	}
}

// Single-underscore KIGUMI_ variables are core's own and the CLI's, never
// config.
func TestEnvIgnoresOtherVariables(t *testing.T) {
	cfg := mustEnv(t, envFile, "KIGUMI_SERVER=http://x", "KIGUMI_TIMEZONE=Asia/Tokyo", "OTHER__SERVER__BASEURL=x")
	if cfg.Timezone != "UTC" || len(cfg.env) != 0 {
		t.Errorf("timezone %q, env %v", cfg.Timezone, cfg.env)
	}
}

func TestEnvPlugins(t *testing.T) {
	file := envFile + "  - name: catalog-source-git\n    run: ./git\n    config:\n      pageSize: 10\n      repo_url: x\n"
	cfg := mustEnv(t, file,
		"KIGUMI__PLUGINS__CATALOG_SOURCE_GIT__CONFIG__PAGESIZE=50",
		"KIGUMI__PLUGINS__CATALOG_SOURCE_GIT__CONFIG__REPO_URL=https://git.example.com",
		"KIGUMI__PLUGINS__CATALOG_SOURCE_GIT__CONFIG__NEW_KEY=on",
		`KIGUMI__PLUGINS__CATALOG_SOURCE_GIT__CONFIG__FILTERS={"kinds": ["Component"]}`,
		"KIGUMI__PLUGINS__CATALOG_SOURCE_GIT__ENV__OTEL_EXPORTER_OTLP_HEADERS=a=b",
		`KIGUMI__PLUGINS__CATALOG_SOURCE_GIT__DELEGATION__CATALOG_SOURCE_V1=["catalog.entity.read"]`,
		"KIGUMI__PLUGINS__NOTIFY_EMAIL__RUN=./notify-email",
		"KIGUMI__PLUGINS__NOTIFY_EMAIL__CONFIG__TEXT=a: b",
	)
	if len(cfg.Plugins) != 3 {
		t.Fatalf("plugins = %d", len(cfg.Plugins))
	}
	git, mail := cfg.Plugins[1], cfg.Plugins[2]
	want := map[string]any{"pageSize": 50, "repo_url": "https://git.example.com", "newKey": "on", "filters": map[string]any{"kinds": []any{"Component"}}}
	if !reflect.DeepEqual(git.Config, want) {
		t.Errorf("config = %#v", git.Config)
	}
	if git.Env["OTEL_EXPORTER_OTLP_HEADERS"] != "a=b" || !reflect.DeepEqual(git.Delegation["catalog-source.v1"], []string{"catalog.entity.read"}) {
		t.Errorf("env %v, delegation %v", git.Env, git.Delegation)
	}
	if mail.Name != "notify-email" || !strings.HasSuffix(mail.Run, "notify-email") || mail.Config["text"] != "a: b" {
		t.Errorf("added plugin = %+v", mail)
	}
}

func TestEnvOnly(t *testing.T) {
	cfg := mustEnv(t, "", "KIGUMI__PLUGINS__A__RUN=./a", "KIGUMI__SERVER__LISTEN=:9000")
	if cfg.APIVersion != Version || cfg.Server.Listen != ":9000" || cfg.Plugins[0].Name != "a" {
		t.Errorf("cfg = %+v", cfg)
	}
	_, err := parseEnv(t, "", "KIGUMI__SERVER__LISTEN=:9000")
	if err == nil || !strings.HasPrefix(err.Error(), "plugins: ") {
		t.Errorf("err = %v, want plugins: without a line", err)
	}
	if _, err := LoadEnv("", []string{"PATH=/bin"}); err == nil || !strings.Contains(err.Error(), EnvPrefix) {
		t.Errorf("err = %v", err)
	}
}

func TestLoadEnvFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kigumi.yml")
	if err := os.WriteFile(path, []byte(envFile), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadEnv(path, []string{"KIGUMI__TIMEZONE=Europe/Berlin"})
	if err != nil || cfg.Timezone != "Europe/Berlin" {
		t.Fatalf("cfg %v, err %v", cfg, err)
	}
}

func TestEnvErrorsNameTheVariable(t *testing.T) {
	tests := []struct{ env, want string }{
		{"KIGUMI__SERVER__NOPE=1", "KIGUMI__SERVER__NOPE: server has no setting NOPE"},
		{"KIGUMI__NOPE=1", "KIGUMI__NOPE: no setting NOPE"},
		{"KIGUMI__SERVER____LISTEN=1", "KIGUMI__SERVER____LISTEN: levels are separated by exactly two underscores"},
		{"KIGUMI__SERVER__RATELIMIT__USER__PERMINUTE=many", `KIGUMI__SERVER__RATELIMIT__USER__PERMINUTE: server.rateLimit.user.perMinute: must be a whole number, got "many"`},
		{"KIGUMI__TELEMETRY__TRACING__ENABLED=yes", `KIGUMI__TELEMETRY__TRACING__ENABLED: telemetry.tracing.enabled: must be true or false, got "yes"`},
		{"KIGUMI__SERVER__TRUSTED_PROXIES=10.0.0.0/8", "KIGUMI__SERVER__TRUSTED_PROXIES: server.trustedProxies: must be a JSON list"},
		{"KIGUMI__SERVER={", "KIGUMI__SERVER: server: must be JSON"},
		{"KIGUMI__AUDIT__SINKS__PLUGIN=x", "KIGUMI__AUDIT__SINKS__PLUGIN: audit.sinks is a list: set it whole, as JSON"},
		{"KIGUMI__SERVER__LISTEN__PORT=1", "KIGUMI__SERVER__LISTEN__PORT: server.listen has no setting PORT"},
		// Checked as the file is, the variable named.
		{"KIGUMI__TIMEZONE=Mars/Base", "KIGUMI__TIMEZONE: timezone: "},
		{"KIGUMI__PLUGINS__A__MOUNT=nope", "KIGUMI__PLUGINS__A__MOUNT: plugins[0].mount: "},
		{"KIGUMI__PLUGINS__B__MOUNT=/b", "KIGUMI__PLUGINS__B__MOUNT: plugins[1]: exactly one of run or url is required"},
	}
	for _, tt := range tests {
		_, err := parseEnv(t, envFile, tt.env)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.env, err, tt.want)
		}
	}
}

func TestEnvSameSettingTwice(t *testing.T) {
	_, err := parseEnv(t, envFile, "KIGUMI__SERVER__BASEURL=a", "KIGUMI__SERVER__BASE_URL=b")
	if err == nil || !strings.Contains(err.Error(), "KIGUMI__SERVER__BASE_URL: server.baseUrl: also set by KIGUMI__SERVER__BASEURL") {
		t.Errorf("err = %v", err)
	}
}

// A whole object as JSON, refined by deeper variables, whatever order the
// environment lists them in.
func TestEnvObjectThenKeys(t *testing.T) {
	cfg := mustEnv(t, envFile, "KIGUMI__SERVER__LISTEN=:7000", `KIGUMI__SERVER={"listen": ":6000", "baseUrl": "https://a.example.com"}`)
	if cfg.Server.Listen != ":7000" || cfg.Server.BaseURL != "https://a.example.com" {
		t.Errorf("server = %+v", cfg.Server)
	}
}

// Values from the environment are taken as they are: ${NAME} in one is
// text, not another variable.
func TestEnvValuesNotExpanded(t *testing.T) {
	cfg, err := parse([]byte(envFile), t.TempDir(), env(map[string]string{"X": "expanded"}), []string{"KIGUMI__PLUGINS__A__CONFIG__PASSWORD=p${X}w"})
	if err != nil || cfg.Plugins[0].Config["password"] != "p${X}w" {
		t.Fatalf("config %v, err %v", cfg.Plugins[0].Config, err)
	}
}

func TestEnvFileValues(t *testing.T) {
	dir := t.TempDir()
	secret := filepath.Join(dir, "secret")
	if err := os.WriteFile(secret, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := mustEnv(t, envFile+"  - name: b\n    url: http://b:8080\n    tokenFile: x\n",
		"KIGUMI__SERVER__BASE_URL_FILE="+secret,
		"KIGUMI__PLUGINS__A__CONFIG__CLIENT_SECRET_FILE="+secret,
		"KIGUMI__PLUGINS__A__ENV__API_TOKEN_FILE="+secret,
		// A setting whose own name ends in File is that setting.
		"KIGUMI__PLUGINS__B__TOKEN_FILE=/run/token",
	)
	p := cfg.Plugins[0]
	if cfg.Server.BaseURL != "s3cret" || p.Config["clientSecret"] != "s3cret" || p.Env["API_TOKEN"] != "s3cret" || !strings.HasSuffix(cfg.Plugins[1].TokenFile, "/run/token") {
		t.Errorf("baseUrl %q, config %v, env %v, tokenFile %q", cfg.Server.BaseURL, p.Config, p.Env, cfg.Plugins[1].TokenFile)
	}
	_, err := parseEnv(t, envFile, "KIGUMI__SERVER__BASE_URL_FILE="+filepath.Join(dir, "missing"))
	if err == nil || !strings.Contains(err.Error(), "KIGUMI__SERVER__BASE_URL_FILE: read ") {
		t.Errorf("missing file: %v", err)
	}
	big := filepath.Join(dir, "big")
	if err := os.WriteFile(big, make([]byte, maxEnvFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := parseEnv(t, envFile, "KIGUMI__SERVER__BASE_URL_FILE="+big); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("big file: %v", err)
	}
	_, err = parseEnv(t, envFile, "KIGUMI__SERVER__RATE_LIMIT__USER__PER_MINUTE_FILE="+secret)
	if err == nil || strings.Contains(err.Error(), "s3cret") || !strings.Contains(err.Error(), "the value in "+secret+" does not fit: must be a whole number") {
		t.Errorf("wrong type from a file: %v", err)
	}
	if _, err := parseEnv(t, envFile, "KIGUMI__SERVER__NOPE_FILE="+secret); err == nil || !strings.Contains(err.Error(), "server has no setting NOPE_FILE") {
		t.Errorf("no setting: %v", err)
	}
}

// The hashes the audit trail compares change with the variables set, by
// name, never with their values: a secret's hash is never written down.
func TestEnvHashes(t *testing.T) {
	base := mustEnv(t, envFile)
	a := mustEnv(t, envFile, "KIGUMI__PLUGINS__A__CONFIG__PASSWORD=one", "KIGUMI__TIMEZONE=Asia/Tokyo")
	b := mustEnv(t, envFile, "KIGUMI__PLUGINS__A__CONFIG__PASSWORD=two", "KIGUMI__TIMEZONE=Asia/Tokyo")
	if a.Hash == base.Hash || a.Sections["plugins.a"] == base.Sections["plugins.a"] || a.Sections["timezone"] == "" {
		t.Errorf("env not in the hashes: %v vs %v", a.Sections, base.Sections)
	}
	if a.Hash != b.Hash || !reflect.DeepEqual(a.Sections, b.Sections) {
		t.Error("a value changed the hashes")
	}
	if a.Sections["server"] != base.Sections["server"] {
		t.Error("a section env did not touch changed")
	}
}

// What a replica has of its own does not make its config another one.
func TestSharedHash(t *testing.T) {
	base := mustEnv(t, envFile)
	if base.SharedHash != base.Hash {
		t.Error("no variables, two hashes")
	}
	for _, path := range replicaOwn {
		name := "KIGUMI__" + strings.ToUpper(strings.NewReplacer(".", "__", "dataDir", "data_dir").Replace(path))
		v := "own"
		if strings.HasSuffix(path, "listen") {
			v = "127.0.0.1:9999"
		}
		c := mustEnv(t, envFile, name+"="+v)
		if c.Hash == base.Hash || c.SharedHash != base.SharedHash {
			t.Errorf("%s: another config", path)
		}
	}
	if c := mustEnv(t, envFile, "KIGUMI__TIMEZONE=Asia/Tokyo", "KIGUMI__AUDIT__INSTANCE=own"); c.SharedHash == base.SharedHash || c.SharedHash != mustEnv(t, envFile, "KIGUMI__TIMEZONE=Asia/Tokyo").SharedHash {
		t.Error("a shared setting is not told apart")
	}
}

func TestShow(t *testing.T) {
	file := envFile + "    config:\n      apiKey: k\n      region: ${REGION}\n  - name: b\n    url: http://b:8080\n    token: ${TOKEN}\n"
	cfg, err := parse([]byte(file), t.TempDir(), env(map[string]string{"TOKEN": "t0ken", "REGION": "eu"}),
		[]string{"KIGUMI__TIMEZONE=Asia/Tokyo", "KIGUMI__PLUGINS__A__ENV__DEBUG=1"})
	if err != nil {
		t.Fatal(err)
	}
	out, err := cfg.Show(true)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{
		"timezone: Asia/Tokyo # KIGUMI__TIMEZONE",
		"token: <redacted> # line 10 ${TOKEN}",
		"apiKey: <redacted> # line 6",
		"region: eu # line 7 ${REGION}",
		"DEBUG: <redacted> # KIGUMI__PLUGINS__A__ENV__DEBUG",
		"listen: :8080 # default",
		"name: a # line 3",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("show lacks %q:\n%s", want, s)
		}
	}
	for _, leak := range []string{"t0ken", "title:"} {
		if strings.Contains(s, leak) {
			t.Errorf("show has %q:\n%s", leak, s)
		}
	}
	plain, _ := cfg.Show(false)
	if strings.Contains(string(plain), "#") {
		t.Errorf("comments without origins:\n%s", plain)
	}
}

// Every key of kigumi.yml can be set from the environment: walking the
// config's types, each leaf's variable sets that leaf.
func TestEnvReachesEveryKey(t *testing.T) {
	var leaves []string
	var walk func(t reflect.Type, segs []string, seen map[reflect.Type]bool)
	walk = func(rt reflect.Type, segs []string, seen map[reflect.Type]bool) {
		for rt.Kind() == reflect.Pointer {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct || seen[rt] {
			leaves = append(leaves, strings.Join(segs, "__"))
			return
		}
		seen = mapsWith(seen, rt)
		for f := range rt.Fields() {
			key, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			if key == "" || key == "-" {
				continue
			}
			next := append(slices.Clone(segs), screaming(key))
			switch {
			case f.Type == reflect.TypeFor[[]PluginRef]():
				walk(f.Type.Elem(), append(next, "SOME_PLUGIN"), seen)
			case f.Type.Kind() == reflect.Map && f.Type.Elem().Kind() == reflect.Struct:
				walk(f.Type.Elem(), append(next, "SOME_KEY"), seen)
			default:
				walk(f.Type, next, seen)
			}
		}
	}
	walk(reflect.TypeFor[Config](), nil, map[reflect.Type]bool{})
	if len(leaves) < 90 {
		t.Fatalf("only %d keys found", len(leaves))
	}
	for _, leaf := range leaves {
		b := &envBinder{readFile: os.ReadFile, paths: map[string]envSetting{}, mine: map[*yaml.Node]bool{}, sections: map[string][]string{}}
		root := &yaml.Node{Kind: yaml.MappingNode}
		errs := b.apply(root, []string{EnvPrefix + leaf + "=x"})
		for _, e := range errs {
			if strings.Contains(e.Msg, "no setting") || strings.Contains(e.Msg, "levels") {
				t.Errorf("%s%s: %s", EnvPrefix, leaf, e.Msg)
			}
		}
	}
}

// The KIGUMI__ variables the docs give set real keys.
func TestEnvDocsExamples(t *testing.T) {
	docs := configDocs(t)
	b, err := os.ReadFile("../../docs/containers.md")
	if err != nil {
		t.Fatal(err)
	}
	docs["containers.md"] = string(b)
	var names []string
	for _, doc := range docs {
		for line := range strings.Lines(doc) {
			if strings.Contains(line, "has no setting") {
				continue // an example of the error
			}
			names = append(names, regexp.MustCompile(`\bKIGUMI__[A-Z0-9_]+`).FindAllString(line, -1)...)
		}
	}
	if len(names) < 5 {
		t.Fatalf("docs give %d KIGUMI__ variables", len(names))
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(names))) {
		if name == "KIGUMI__" || strings.HasSuffix(name, "__") {
			continue
		}
		b := &envBinder{readFile: func(string) ([]byte, error) { return []byte("x"), nil }, paths: map[string]envSetting{}, mine: map[*yaml.Node]bool{}, sections: map[string][]string{}}
		for _, e := range b.apply(&yaml.Node{Kind: yaml.MappingNode}, []string{name + "=x"}) {
			if strings.Contains(e.Msg, "no setting") || strings.Contains(e.Msg, " is a list") {
				t.Errorf("docs give %s: %s", name, e.Msg)
			}
		}
	}
}

func screaming(key string) string {
	var b strings.Builder
	for i, r := range key {
		if r >= 'A' && r <= 'Z' && i > 0 {
			b.WriteByte('_')
		}
		b.WriteRune(r)
	}
	return strings.ToUpper(b.String())
}

func mapsWith(m map[reflect.Type]bool, t reflect.Type) map[reflect.Type]bool {
	out := map[reflect.Type]bool{t: true}
	for k := range m {
		out[k] = true
	}
	return out
}
