// Package charts tests the Helm chart: what it renders is what core reads,
// and its copies and docs match their sources. It needs helm.
package charts

import (
	"bytes"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/internal/config"
)

var update = flag.Bool("update", false, "write the chart's copies and the values table")

type object = map[string]any

// render runs helm template with values, and answers the objects by
// kind/name, or helm's error.
func render(t *testing.T, values string, args ...string) (map[string]object, string) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm is not installed: the chart is not tested")
	}
	f := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(f, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("helm", append([]string{"template", "idp", "kigumi", "-n", "platform", "-f", f}, args...)...)
	// Never a cluster or settings of whoever runs the tests.
	cmd.Env = append(os.Environ(), "KUBECONFIG=/dev/null", "HELM_CONFIG_HOME="+t.TempDir())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return nil, stderr.String()
	}
	objects := map[string]object{}
	d := yaml.NewDecoder(&stdout)
	for {
		var o object
		if err := d.Decode(&o); err == io.EOF {
			return objects, ""
		} else if err != nil {
			t.Fatalf("the chart renders YAML that can't be read: %v", err)
		}
		if len(o) == 0 {
			continue
		}
		key := o["kind"].(string) + "/" + at(o, "metadata", "name").(string)
		if objects[key] != nil {
			t.Fatalf("%s is rendered twice", key)
		}
		objects[key] = o
	}
}

func mustRender(t *testing.T, values string) map[string]object {
	t.Helper()
	objects, msg := render(t, values)
	if msg != "" {
		t.Fatal(msg)
	}
	return objects
}

// at walks maps by key and lists by index.
func at(v any, path ...any) any {
	for _, p := range path {
		switch p := p.(type) {
		case string:
			m, _ := v.(object)
			v = m[p]
		case int:
			l, _ := v.([]any)
			if p >= len(l) {
				return nil
			}
			v = l[p]
		}
	}
	return v
}

// load reads the rendered kigumi.yml as core does.
func load(t *testing.T, objects map[string]object) *config.Config {
	t.Helper()
	text, _ := at(objects["ConfigMap/idp-kigumi-config"], "data", "kigumi.yml").(string)
	f := filepath.Join(t.TempDir(), "kigumi.yml")
	if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(f)
	if err != nil {
		t.Fatalf("core refuses the chart's kigumi.yml: %v\n%s", err, text)
	}
	return c
}

const ha = `
replicas: 2
secrets: [kigumi]
config:
  server: {baseUrl: "https://idp.example.com"}
  database:
    url: postgres://db.example.com:5432/kigumi
    keyFile: /etc/kigumi/secrets/kigumi/database-key
  audit: {signingKeyFile: /etc/kigumi/secrets/kigumi/audit-key}
plugins:
  notifications: {enabled: true, replicas: 2}
  scaffolder:
    enabled: true
    image: {registry: ghcr.io/acme, repository: scaffolder, tag: "1.2.3"}
  docs: {enabled: false}
ingress: {enabled: true, tlsSecretName: idp-tls}
monitoring: {serviceMonitor: {enabled: true}, prometheusRule: {enabled: true}, dashboard: {enabled: true}}
`

func TestDefaultConfigLoads(t *testing.T) {
	objects := mustRender(t, "")
	c := load(t, objects)
	for _, p := range c.Plugins {
		if want := "/usr/lib/kigumi/plugins/" + p.Name + "/" + p.Name; p.Run != want {
			t.Errorf("%s runs %q, want the bundle's %s", p.Name, p.Run, want)
		}
	}
	for key := range objects {
		if strings.HasPrefix(key, "Deployment/") || strings.HasPrefix(key, "PodDisruptionBudget/") {
			t.Errorf("one replica needs no %s", key)
		}
	}
}

func TestPluginsApart(t *testing.T) {
	objects := mustRender(t, ha)
	c := load(t, objects)
	for name, image := range map[string]string{"notifications": "ghcr.io/kigumi-platform/kigumi-bundle:v0.1.0", "scaffolder": "ghcr.io/acme/scaffolder:1.2.3"} {
		i := slices.IndexFunc(c.Plugins, func(p config.PluginRef) bool { return p.Name == name })
		if i < 0 || c.Plugins[i].URL != "http://idp-kigumi-"+name+":8080" {
			t.Errorf("%s has no address in kigumi.yml: %+v", name, c.Plugins)
		}
		if got := at(objects["Deployment/idp-kigumi-"+name], "spec", "template", "spec", "containers", 0, "image"); got != image {
			t.Errorf("%s has image %v, want %s", name, got, image)
		}
		command := map[bool]string{true: "/usr/lib/kigumi/plugins/notifications/notifications", false: "/usr/local/bin/kigumi-plugin"}[name == "notifications"]
		if got := at(objects["Deployment/idp-kigumi-"+name], "spec", "template", "spec", "containers", 0, "command", 0); got != command {
			t.Errorf("%s runs %v, want %s", name, got, command)
		}
		if at(objects["Service/idp-kigumi-"+name], "spec", "clusterIP") != "None" {
			t.Errorf("%s needs a headless Service: core finds each replica there", name)
		}
		if objects["PersistentVolumeClaim/idp-kigumi-"+name] != nil {
			t.Errorf("%s has a volume although the database keeps its records", name)
		}
	}
	if objects["Deployment/idp-kigumi-docs"] != nil {
		t.Error("docs is not enabled, but runs")
	}
}

// A plugin that keeps SQLite must not lose it with its pod.
func TestPluginKeepsRecordsWithoutDatabase(t *testing.T) {
	objects := mustRender(t, "plugins: {notifications: {enabled: true}}")
	if objects["PersistentVolumeClaim/idp-kigumi-notifications"] == nil {
		t.Error("no volume for its records")
	}
	if got := at(objects["Deployment/idp-kigumi-notifications"], "spec", "strategy", "type"); got != "Recreate" {
		t.Errorf("strategy %v: two pods would share the volume", got)
	}
}

// Core is ready only once these plugins are, so they must reach it before.
func TestTrustRootApartReachesCoreEarly(t *testing.T) {
	objects := mustRender(t, "plugins: {catalog: {enabled: true}}")
	if at(objects["Service/idp-kigumi-early"], "spec", "publishNotReadyAddresses") != true {
		t.Fatal("no Service that has core before it is ready")
	}
	found := false
	for _, e := range at(objects["Deployment/idp-kigumi-catalog"], "spec", "template", "spec", "containers", 0, "env").([]any) {
		found = found || at(e, "value") == "http://idp-kigumi-early:80"
	}
	if !found {
		t.Error("the catalog waits for core to be ready, and core for the catalog")
	}
}

func TestMistakesAreRefused(t *testing.T) {
	for name, c := range map[string]struct{ values, want string }{
		"replicas without a database":      {"replicas: 2", "config.database is needed"},
		"plugin replicas sharing a volume": {"plugins: {notifications: {enabled: true, replicas: 2}}", "can't share a volume"},
		"a plugin placed twice":            {"config: {plugins: [{name: docs, run: /docs}]}\nplugins: {docs: {enabled: true}}", "Remove one"},
		"a plugin listed twice":            {"config: {plugins: [{name: docs}, {name: docs}]}", "is there twice"},
		"an ingress without an address":    {"ingress: {enabled: true}", "need config.server.baseUrl"},
		"a route without a gateway":        {"httpRoute: {enabled: true}", "httpRoute.parentRefs"},
		"a lost audit log":                 {"replicas: 2\npersistence: {enabled: false}\nconfig: {database: {url: postgres://db/k}}", "audit log"},
		"a typo":                           {"replica: 2", "replica"},
		"a typo in a plugin":               {"plugins: {docs: {enable: true}}", "enable"},
	} {
		if _, msg := render(t, c.values); !strings.Contains(msg, c.want) {
			t.Errorf("%s: got %q, want an error with %q", name, msg, c.want)
		}
	}
}

// Every pod is locked down, whatever adds one.
func TestPodsAreHardened(t *testing.T) {
	for key, o := range mustRender(t, ha) {
		pod := at(o, "spec", "template", "spec")
		if o["kind"] == "Pod" {
			pod = o["spec"]
		}
		if pod == nil {
			continue
		}
		if at(pod, "automountServiceAccountToken") != false || at(pod, "securityContext", "runAsNonRoot") != true {
			t.Errorf("%s: has a Kubernetes token or may run as root", key)
		}
		for i := range at(pod, "containers").([]any) {
			c := at(pod, "containers", i)
			s := at(c, "securityContext")
			if at(s, "readOnlyRootFilesystem") != true || at(s, "allowPrivilegeEscalation") != false || at(s, "capabilities", "drop", 0) != "ALL" {
				t.Errorf("%s: container %v is not locked down", key, at(c, "name"))
			}
			if at(c, "resources", "limits", "memory") == nil || at(c, "resources", "requests", "cpu") == nil {
				t.Errorf("%s: container %v has no memory limit or CPU request", key, at(c, "name"))
			}
		}
	}
}

// Selectors decide which pods a Service or policy covers: each must match
// exactly the pods of one component.
func TestSelectorsMatchOneComponent(t *testing.T) {
	objects := mustRender(t, ha)
	pods := map[string]object{}
	for key, o := range objects {
		if l, ok := at(o, "spec", "template", "metadata", "labels").(object); ok {
			pods[key] = l
		}
	}
	for key, o := range objects {
		var sel object
		switch o["kind"] {
		case "Service":
			sel, _ = at(o, "spec", "selector").(object)
		case "PodDisruptionBudget", "Deployment", "StatefulSet":
			sel, _ = at(o, "spec", "selector", "matchLabels").(object)
		case "NetworkPolicy":
			sel, _ = at(o, "spec", "podSelector", "matchLabels").(object)
		default:
			continue
		}
		n := 0
		for _, labels := range pods {
			match := len(sel) > 0
			for k, v := range sel {
				match = match && labels[k] == v
			}
			if match {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s selects the pods of %d components, want 1", key, n)
		}
	}
}

// The chart can only hold files of its own, so these are copies.
func TestCopiesMatch(t *testing.T) {
	for src, dst := range map[string]string{
		"../monitoring/prometheus/kigumi-rules.yml": "kigumi/files/kigumi-rules.yml",
		"../monitoring/grafana/kigumi.json":         "kigumi/files/kigumi.json",
	} {
		same(t, dst, read(t, src))
	}
}

// TestValuesTable writes the values table of docs/kubernetes.md from
// values.yaml, whose comments are its descriptions.
func TestValuesTable(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(read(t, "kigumi/values.yaml")), &doc); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("| Value | Meaning |\n|---|---|\n")
	var walk func(prefix string, n *yaml.Node)
	walk = func(prefix string, n *yaml.Node) {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			name := prefix + k.Value
			if _, desc, ok := strings.Cut(k.HeadComment, "# -- "); ok {
				desc = strings.ReplaceAll(desc, "\n# ", " ")
				if strings.Contains(regexp.MustCompile("`[^`]*`").ReplaceAllString(desc, ""), "<") {
					t.Errorf("values.yaml: %s has a < outside code, which a browser takes for a tag", name)
				}
				b.WriteString("| `" + name + "` | " + desc + defaultOf(v) + " |\n")
				continue
			}
			if v.Kind != yaml.MappingNode || len(v.Content) == 0 {
				t.Errorf("values.yaml: %s has no # -- description", name)
				continue
			}
			walk(name+".", v)
		}
	}
	walk("", doc.Content[0])
	page := read(t, "../docs/kubernetes.md")
	re := regexp.MustCompile(`(?s)(<!-- values: made from values.yaml -->\n).*?(<!-- /values -->)`)
	if !re.MatchString(page) {
		t.Fatal("docs/kubernetes.md has no values table")
	}
	same(t, "../docs/kubernetes.md", re.ReplaceAllStringFunc(page, func(m string) string {
		s := re.FindStringSubmatch(m)
		return s[1] + "\n" + b.String() + "\n" + s[2]
	}))
}

// defaultOf is a sentence with n's default, empty when there is none.
func defaultOf(n *yaml.Node) string {
	switch {
	case n.Kind == yaml.ScalarNode && n.Value == "":
		return ""
	case n.Kind == yaml.ScalarNode:
		return " Default: `" + n.Value + "`."
	case len(n.Content) == 0:
		return ""
	case n.Kind == yaml.SequenceNode && len(n.Content) == 1 && n.Content[0].Kind == yaml.ScalarNode:
		return " Default: `[" + n.Content[0].Value + "]`."
	}
	return " The default is in `values.yaml`."
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func same(t *testing.T, path, want string) {
	t.Helper()
	if *update {
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if b, _ := os.ReadFile(path); string(b) != want {
		t.Errorf("%s is out of date: go test ./charts -update", path)
	}
}

// A release's chart names its version, registry and the bundle's digest,
// and still renders.
func TestPackage(t *testing.T) {
	dir, digest := t.TempDir(), "sha256:"+strings.Repeat("ab", 32)
	out, err := exec.Command("./package.sh", "1.2.3-rc.1", "ghcr.io/acme", digest, dir).CombinedOutput()
	if err != nil {
		t.Fatalf("package.sh: %v\n%s", err, out)
	}
	got, err := exec.Command("helm", "template", "x", filepath.Join(dir, "kigumi-1.2.3-rc.1.tgz")).CombinedOutput()
	if err != nil {
		t.Fatalf("helm template: %v\n%s", err, got)
	}
	if want := "ghcr.io/acme/kigumi-bundle@" + digest; !strings.Contains(string(got), want) {
		t.Errorf("the packaged chart does not run %s", want)
	}
	if want := `app.kubernetes.io/version: "v1.2.3-rc.1"`; !strings.Contains(string(got), want) {
		t.Errorf("the packaged chart has no %s, the release's tag", want)
	}
	if out, err := exec.Command("./package.sh", "1.2.3", "ghcr.io/acme", "latest", dir).CombinedOutput(); err == nil {
		t.Errorf("package.sh took a tag for a digest: %s", out)
	}
}
