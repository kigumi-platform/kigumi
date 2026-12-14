package manifest

import (
	"strings"
	"testing"
)

// A plugin declares audit types of its own, held to the contracts' rules,
// and may record those and its capabilities' types, never core's or a
// capability's it does not provide.
func TestAuditTypes(t *testing.T) {
	const head = "apiVersion: kigumi/v1\nname: app\nversion: \"1\"\nprovides: [cli-login.v1]\n"
	good := head + `audit:
  types:
    - type: app.thing.make
      description: A thing was made.
      class: entity_management
      severity: low
      resource: entity
      schema:
        type: object
        additionalProperties: false
        properties:
          count: { type: integer, description: How many. }
`
	m := mustParse(t, good)
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	for typ, want := range map[string]bool{
		"app.thing.make":         true,  // its own
		"cli-login.token.issue":  true,  // a capability's it provides
		"workflow.run.start":     false, // a capability's it does not
		"core.session.signin":    false, // core's
		"app.thing.other":        false, // undeclared
		"token-exchange.token.x": false,
	} {
		if _, ok := m.AuditType(typ); ok != want {
			t.Errorf("AuditType(%s) = %v, want %v", typ, ok, want)
		}
	}
	for name, c := range map[string]struct{ yaml, want string }{
		"another's name": {strings.Replace(good, "app.thing.make", "other.thing.make", 1), "must start with app."},
		"a contract's":   {strings.Replace(good, "app.thing.make", "cli-login.token.issue", 1), "must start with app."},
		"secret field":   {strings.Replace(good, "count:", "apiKey:", 1), "named like a secret"},
		"open schema":    {strings.Replace(good, "additionalProperties: false", "additionalProperties: true", 1), "additionalProperties: false"},
		"duplicate":      {good + "    - type: app.thing.make\n      description: Again.\n      class: entity_management\n      severity: low\n", "duplicate"},
	} {
		err := mustParse(t, c.yaml).Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}
