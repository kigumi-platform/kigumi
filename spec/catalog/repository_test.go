package catalog_test

import (
	"slices"
	"strings"
	"testing"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

// Every way a host writes a repository, its page, https clone and SSH
// clone URL, is the same repository.
func TestRepositoryIdentity(t *testing.T) {
	for want, urls := range map[string][]string{
		"github.com/acme/payments": {
			"https://github.com/acme/payments", "https://github.com/Acme/Payments.git", "https://github.com/acme/payments/",
			"git@github.com:acme/payments.git", "ssh://git@github.com/acme/payments.git", "ssh://git@github.com:22/acme/payments",
			"https://github.com/acme/payments/tree/main/services/api", "https://github.com/acme/payments?tab=readme#top",
			"https://token@github.com/acme/payments.git",
		},
		"gitlab.com/acme/platform/payments": {
			"https://gitlab.com/acme/platform/payments", "git@gitlab.com:acme/platform/payments.git",
			"https://gitlab.com/acme/platform/payments/-/tree/main",
		},
		"bitbucket.org/acme/payments": {
			"https://bitbucket.org/acme/payments", "git@bitbucket.org:acme/payments.git", "https://bitbucket.org/acme/payments/src/main/",
		},
		// Bitbucket Data Center.
		"git.acme.com/pay/payments": {
			"https://git.acme.com/scm/pay/payments.git", "https://git.acme.com/projects/PAY/repos/payments/browse",
			"ssh://git@git.acme.com:7999/pay/payments.git", "https://git.acme.com:8443/scm/pay/payments.git",
		},
		"git.acme.com/~alice/notes": {
			"https://git.acme.com/scm/~alice/notes.git", "https://git.acme.com/users/alice/repos/notes/browse",
		},
		// Azure DevOps, new and old hosts.
		"dev.azure.com/acme/shop/payments": {
			"https://dev.azure.com/acme/shop/_git/payments", "https://acme@dev.azure.com/acme/shop/_git/payments",
			"git@ssh.dev.azure.com:v3/acme/shop/payments", "https://acme.visualstudio.com/shop/_git/payments",
			"https://acme.visualstudio.com/DefaultCollection/shop/_git/payments", "acme@vs-ssh.visualstudio.com:v3/acme/shop/payments",
		},
		"gitea.acme.com/acme/payments": {"https://gitea.acme.com/acme/payments.git", "git@gitea.acme.com:acme/payments.git"},
		// Registries: the port tells two apart.
		"ghcr.io/acme/payments":            {"oci://ghcr.io/acme/payments", "ghcr.io/acme/payments", "oci://ghcr.io:443/acme/payments"},
		"localhost:5000/payments":          {"oci://localhost:5000/payments", "localhost:5000/payments"},
		"charts.acme.com":                  {"https://charts.acme.com", "https://charts.acme.com/"},
		"registry.acme.com:5000/a/b/c/d/e": {"oci://registry.acme.com:5000/a/b/c/d/e"},
	} {
		for _, u := range urls {
			if got, err := catalog.RepositoryIdentity(u); err != nil || got != want {
				t.Errorf("%s: %q %v, want %q", u, got, err, want)
			}
		}
	}
	for _, bad := range []string{"", "ftp://host/x", "payments", "/srv/git/payments", "file:///srv/payments.git"} {
		if got, err := catalog.RepositoryIdentity(bad); err == nil {
			t.Errorf("%q is %q", bad, got)
		}
	}
}

func TestRepositoryChecks(t *testing.T) {
	for _, c := range []struct{ spec, want string }{
		{`{type: git, url: "https://github.com/acme/payments", sshUrl: "git@github.com:acme/payments.git", owner: a, defaultBranch: main}`, ""},
		{`{type: oci, url: "oci://ghcr.io/acme/payments", owner: a}`, ""},
		{`{type: helm, url: "https://charts.acme.com", owner: a}`, ""},
		{`{type: helm, url: "oci://ghcr.io/acme/charts", owner: a}`, ""},
		{`{type: svn, url: "https://svn.acme.com/x", owner: a}`, "spec.type: required, one of git, oci or helm"},
		{`{type: git, owner: a}`, "spec.url: required"},
		{`{type: git, url: "git@github.com:acme/payments.git", owner: a}`, "spec.url: want the https URL of a git repository"},
		{`{type: git, url: "https://alice@github.com/acme/payments", owner: a}`, "spec.url: no user name or password"},
		{`{type: git, url: "https://alice:hunter2@github.com/acme/payments", owner: a}`, "spec.url holds what looks like a password in a URL"},
		{`{type: git, url: "https://github.com/acme/payments?x=1", owner: a}`, "spec.url: no query or fragment"},
		{`{type: git, url: "https://github.com", owner: a}`, "spec.url: no path"},
		{`{type: oci, url: "https://ghcr.io/acme/payments", owner: a}`, "spec.url: want oci://"},
		{`{type: oci, url: "oci://ghcr.io/acme/payments", owner: a, defaultBranch: main}`, "spec.defaultBranch: only a git repository"},
		{`{type: helm, url: "https://charts.acme.com", owner: a, sshUrl: "git@x.com:a/b"}`, "spec.sshUrl: only a git repository"},
		{`{type: oci, url: "oci://ghcr.io/a/b", owner: a, credentials: {webhook: {store: v, key: k}}}`, "spec.credentials.webhook: only a git repository"},
		{`{type: git, url: "https://github.com/acme/payments", owner: a, sshUrl: "git@github.com:acme/ledger.git"}`, "spec.sshUrl: it is github.com/acme/ledger, but spec.url is github.com/acme/payments"},
		{`{type: git, url: "https://github.com/acme/payments", owner: a, sshUrl: "https://github.com/acme/payments"}`, "spec.sshUrl: want an SSH clone URL"},
		{`{type: git, url: "https://github.com/acme/payments", owner: a, credentials: {read: ghp_notarealtoken}}`, "spec.credentials.read: want {store, key}"},
		{`{type: git, url: "https://github.com/acme/payments", owner: a, credentials: {read: {store: vault}}}`, "spec.credentials.read: key is required"},
	} {
		_, probs := core.Decode(node(t, "{apiVersion: kigumi/v1, kind: Repository, metadata: {name: r}, spec: "+c.spec+"}"))
		switch {
		case c.want == "" && len(probs) > 0:
			t.Errorf("%s: %q", c.spec, probs)
		case c.want != "" && !slices.ContainsFunc(probs, func(p string) bool { return strings.HasPrefix(p, c.want) }):
			t.Errorf("%s: no %q in %q", c.spec, c.want, probs)
		}
		for _, p := range probs {
			if strings.Contains(p, "hunter2") || strings.Contains(p, "ghp_") {
				t.Errorf("a problem repeats a secret: %q", p)
			}
		}
	}
}

// A kind's spec.repositories makes relations to the Repositories, and
// names folders the same way for every tool.
func TestRepositoryLinks(t *testing.T) {
	e, probs := core.Decode(node(t, `
apiVersion: kigumi/v1
kind: Component
metadata: {name: api}
spec:
  repositories:
    - {repository: payments, path: services/api}
    - {repository: "repository:ops/gitops"}`))
	if len(probs) > 0 {
		t.Fatal(probs)
	}
	want := []catalog.Ref{
		{"repositories[0].repository", "usesRepository", "repositoryOf", "repository:default/payments"},
		{"repositories[1].repository", "usesRepository", "repositoryOf", "repository:ops/gitops"},
	}
	if !slices.Equal(e.Refs, want) {
		t.Errorf("%+v", e.Refs)
	}
	for path, want := range map[string]string{
		"services/api": "", "services/api/": "", "a": "",
		"/services": "relative", "./services": "no . or ..", "a/../b": "no . or ..", "a//b": "empty folder", `a\b`: "separated by /", "": "empty",
	} {
		_, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Instance, metadata: {name: i}, spec: {instanceOf: a, environment: e, repositories: [{repository: r, path: "`+strings.ReplaceAll(path, `\`, `\\`)+`"}]}}`))
		switch {
		case want == "" && len(probs) > 0:
			t.Errorf("%q: %q", path, probs)
		case want != "" && !slices.ContainsFunc(probs, func(p string) bool {
			return strings.HasPrefix(p, "spec.repositories[0].path: ") && strings.Contains(p, want)
		}):
			t.Errorf("%q: no %q in %q", path, want, probs)
		}
	}
	for _, c := range []struct {
		dir, p string
		in     bool
	}{
		{"", "anything/at/all", true}, {"services/api", "services/api/main.go", true}, {"services/api/", "services/api", true},
		{"services/api", "services/apis/main.go", false}, {"services/api", "services", false},
	} {
		if got := catalog.RepositoryPathContains(c.dir, c.p); got != c.in {
			t.Errorf("%q holds %q: %v", c.dir, c.p, got)
		}
	}
}

// What looks like a secret, anywhere in an entity, stops it loading; the
// problem says where and what, never the value.
func TestSecretsRefused(t *testing.T) {
	for _, c := range []struct{ doc, at, what string }{
		{`metadata: {name: a, annotations: {acme/token: ghp_0123456789abcdefghijklmnopqrstuvwxyzAB}}`, "metadata.annotations.acme/token", "a GitHub token"},
		{`metadata: {name: a, description: "use glpat-abcdefghij0123456789 to push"}`, "metadata.description", "a GitLab token"},
		{`metadata: {name: a}
spec: {notes: ["ok", "-----BEGIN OPENSSH PRIVATE KEY-----\nabc"]}`, "spec.notes[1]", "a private key"},
		{`metadata: {name: a, links: [{url: "https://alice:s3cret@git.acme.com/x"}]}`, "metadata.links[0].url", "a password in a URL"},
		{`metadata: {name: a}
spec: {aws: AKIAIOSFODNN7EXAMPLE}`, "spec.aws", "an AWS access key"},
		{`metadata: {name: a, labels: {slack: xoxb-1234567890-abcdef}}`, "metadata.labels.slack", "a Slack token"},
	} {
		e, probs := core.Decode(node(t, "apiVersion: kigumi/v1\nkind: Component\n"+c.doc))
		want := c.at + " holds what looks like " + c.what + ": secrets never go in the catalog"
		if e != nil || !slices.ContainsFunc(probs, func(p string) bool { return strings.HasPrefix(p, want) }) {
			t.Errorf("%s: %v %q", c.at, e != nil, probs)
		}
		for _, p := range probs {
			for _, secret := range []string{"ghp_0", "glpat-", "PRIVATE KEY", "s3cret", "AKIA", "xoxb"} {
				if strings.Contains(p, secret) {
					t.Errorf("a problem repeats the secret: %q", p)
				}
			}
		}
	}
	// What only resembles one loads: a certificate, a placeholder a
	// template fills, a user name without a password, a short ghp_.
	for _, doc := range []string{
		`spec: {ca: "-----BEGIN CERTIFICATE-----\nabc"}`,
		`spec: {url: "https://x-access-token:${TOKEN}@github.com/acme/payments"}`,
		`spec: {url: "https://oauth2:{token}@gitlab.com/acme/payments"}`,
		`spec: {url: "ssh://git@git.acme.com:7999/pay/payments.git"}`,
		`spec: {note: "tokens start with ghp_"}`,
	} {
		if e, probs := core.Decode(node(t, "apiVersion: kigumi/v1\nkind: Component\nmetadata: {name: a}\n"+doc)); e == nil || len(probs) > 0 {
			t.Errorf("%s: %v %q", doc, e != nil, probs)
		}
	}
}

// The secret refs of a kind are found from its schema, a built-in kind's
// and an extra kind's that refers to entity.yml's secretRef by its URL.
func TestSecretRefs(t *testing.T) {
	var got []string
	for _, f := range catalog.SecretRefFields {
		got = append(got, f.Kind+"."+f.Name)
	}
	if want := []string{"workflow.secrets{}", "repository.credentials.read", "repository.credentials.write", "repository.credentials.webhook"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	k, err := catalog.ParseKind([]byte(`
x-kigumi-kind: Database
x-kigumi-api-version: data.acme.com/v1
type: object
properties:
  admin: {$ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/secretRef"}
  users:
    type: array
    items:
      type: object
      properties:
        password: {$ref: "#/$defs/cred"}
$defs:
  cred: {$ref: "https://kigumi.sadman.xyz/schemas/catalog/entity.yml#/$defs/secretRef"}
`))
	if err != nil {
		t.Fatal(err)
	}
	set, err := catalog.NewKindSet(k)
	if err != nil {
		t.Fatal(err)
	}
	if got := set.SecretRefs("data.acme.com/v1", "Database"); !slices.Equal(got, []string{"admin", "users[].password"}) {
		t.Errorf("%q", got)
	}
	if got := set.SecretRefs("kigumi/v1", "Repository"); len(got) != 3 {
		t.Errorf("%q", got)
	}
	_, probs := set.Decode(node(t, `{apiVersion: data.acme.com/v1, kind: Database, metadata: {name: d}, spec: {admin: {store: vault, key: db/admin}, users: [{password: plain}]}}`))
	if !slices.ContainsFunc(probs, func(p string) bool { return strings.HasPrefix(p, "spec.users[0].password: want {store, key}") }) || len(probs) != 1 {
		t.Errorf("%q", probs)
	}
}

// A secret's store is a ref wherever it is named: in a mapping, a list or
// a map, whose problems and relations say which value.
func TestSecretStoreRefs(t *testing.T) {
	e, probs := core.Decode(node(t, `{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: d}, spec: {owner: pay, engine: x, workflow: w,
		secrets: {b: {store: "other/shared", key: x/y}, a: {store: prod, key: github, property: token}}}}`))
	if e == nil || len(probs) > 0 {
		t.Fatalf("%v %q", e, probs)
	}
	var got []string
	for _, r := range e.Refs {
		if r.Relation == "usesSecretStore" {
			got = append(got, r.Field+" "+r.Target)
		}
	}
	if want := []string{"secrets.a.store secretstore:default/prod", "secrets.b.store secretstore:other/shared"}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	// Hidden from someone, the store goes and the rest stays.
	cut := catalog.RedactRefs(e.Spec, core.Fields("kigumi/v1", "Workflow"), func(ref string) bool { return ref == "secretstore:default/prod" })
	m := cut["secrets"].(map[string]any)
	if _, ok := m["a"].(map[string]any)["store"]; ok || m["b"].(map[string]any)["store"] != "secretstore:other/shared" {
		t.Errorf("%v", m)
	}
	if e.Spec["secrets"].(map[string]any)["a"].(map[string]any)["store"] != "secretstore:default/prod" {
		t.Error("the entity itself changed")
	}
	for spec, want := range map[string]string{
		`{secrets: {a: plain}}`:                              "spec.secrets.a: want {store, key}",
		`{secrets: {a: {store: "group:x", key: k}}}`:         "spec.secrets.a.store: ",
		`{secrets: {a: {store: prod, key: ../billing/key}}}`: "spec.secrets.a: key: no . or ..",
		`{secrets: {a: {store: prod, key: /teams/billing}}}`: "spec.secrets.a: key: no / at its start",
	} {
		_, probs := core.Decode(node(t, "{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: d}, spec: "+spec+"}"))
		if !slices.ContainsFunc(probs, func(p string) bool { return strings.HasPrefix(p, want) }) {
			t.Errorf("%s: %q, want %q", spec, probs, want)
		}
	}
}

// A store's path, and a folder of it, never lead out of it.
func TestSecretPaths(t *testing.T) {
	for _, p := range []string{"teams/payments", "a", "a b/c.d", "..a/b"} {
		if msg := catalog.CheckSecretPath(p); msg != "" {
			t.Errorf("%q: %s", p, msg)
		}
	}
	for _, p := range []any{nil, 1, "", " ", "/a", "a/", "a//b", "a/../b", "..", "./a", "a/ .. /b", `a\b`, "a\nb"} {
		if catalog.CheckSecretPath(p) == "" {
			t.Errorf("%q passes", p)
		}
	}
	for doc, want := range map[string]string{
		"{kind: SecretStore, spec: {owner: pay, connection: vault, path: ../x}}":                     "spec.path: no . or ..",
		"{kind: Component, spec: {owner: pay, secretPaths: [{store: prod, path: a/../../billing}]}}": "spec.secretPaths[0].path: no . or ..",
	} {
		e, probs := core.Decode(node(t, "{apiVersion: kigumi/v1, metadata: {name: d}, "+doc[1:]))
		if e == nil || !slices.ContainsFunc(probs, func(p string) bool { return strings.HasPrefix(p, want) }) {
			t.Errorf("%s: %q, want %q", doc, probs, want)
		}
	}
}
