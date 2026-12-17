package manifest

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec"
	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// The plugin protocol's Manifest schema states the limits core enforces
// here, so a plugin's own tests, which check its manifest against the
// schema, fail where core would refuse to start it.
func TestLimitsInProtocol(t *testing.T) {
	b, err := spec.FS.ReadFile("plugin/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	at := func(path string) any {
		var v any = doc["components"].(map[string]any)["schemas"].(map[string]any)["Manifest"]
		for k := range strings.SplitSeq(path, ".") {
			m, _ := v.(map[string]any)
			v = m[k]
		}
		return v
	}
	for path, want := range map[string]int{
		"properties.title.maxLength":                                      maxTitle,
		"properties.permissions.maxItems":                                 maxPermissions,
		"properties.permissions.items.properties.description.minLength":   1,
		"properties.permissions.items.properties.description.maxLength":   maxPermDescription,
		"properties.notifications.maxItems":                               maxTopics,
		"properties.notifications.items.properties.title.maxLength":       maxTopicTitle,
		"properties.notifications.items.properties.description.maxLength": maxTopicDetail,
		"properties.audit.properties.types.maxItems":                      maxAuditTypes,
	} {
		if got, _ := at(path).(int); got != want {
			t.Errorf("Manifest.%s: %v, core enforces %d", path, at(path), want)
		}
	}
}

// The protocol's audit type classes and severities are the audit trail's.
func TestAuditEnumsInProtocol(t *testing.T) {
	b, err := spec.FS.ReadFile("plugin/openapi.yml")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas struct {
				Manifest struct {
					Properties struct {
						Audit struct {
							Properties struct {
								Types struct {
									Items struct {
										Properties struct {
											Class    struct{ Enum []string }
											Severity struct{ Enum []string }
											Activity struct{ Enum []string }
										}
									}
								}
							}
						}
					}
				} `yaml:"Manifest"`
			}
		}
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	p := doc.Components.Schemas.Manifest.Properties.Audit.Properties.Types.Items.Properties
	if !slices.Equal(p.Activity.Enum, audit.Activities) {
		t.Errorf("Manifest.audit.types: activity %v; the audit trail's are %v", p.Activity.Enum, audit.Activities)
	}
	if !slices.Equal(p.Class.Enum, audit.Classes) || !slices.Equal(p.Severity.Enum, audit.Severities) {
		t.Errorf("Manifest.audit.types: class %v, severity %v; the audit trail's are %v, %v", p.Class.Enum, p.Severity.Enum, audit.Classes, audit.Severities)
	}
}
