package catalog_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/spec/catalog"
)

func TestWorkflowTriggers(t *testing.T) {
	for _, c := range []struct{ spec, want string }{
		{`triggers: [{name: t, serviceAccount: ci, repository: {ref: r, push: {paths: {include: ["services/**"]}}}}]`, ""},
		{`{targets: [{kinds: [component]}], triggers: [{name: t, serviceAccount: ci, target: matchedEntities, repository: {fromTargets: true, push: {}}}]}`, ""},
		{`triggers: [{name: t, serviceAccount: ci, repository: {ref: r, push: {}}}, {name: t, serviceAccount: ci, repository: {ref: r, tag: {}}}]`, "spec.triggers[1].name: t is the name of another trigger"},
		{`triggers: [{name: t, serviceAccount: ci, repository: {ref: r, push: {paths: {exclude: ["docs**"]}}}}]`, "spec.triggers[0].repository.push.paths: glob docs** has ** within a part"},
		{`triggers: [{name: t, serviceAccount: ci, repository: {ref: r, tag: {tags: {include: ["v[0-9"]}}}}]`, "spec.triggers[0].repository.tag.tags: glob v[0-9 has a [ with no ]"},
		{`triggers: [{name: t, serviceAccount: ci, target: matchedEntities, repository: {fromTargets: true, push: {}}}]`, "spec.triggers[0].repository.fromTargets: the Workflow has no targets"},
		{`{targets: [{kinds: [component]}], triggers: [{name: t, serviceAccount: ci, repository: {fromTargets: true, push: {}}}]}`, "spec.triggers[0].repository.fromTargets: needs target: matchedEntities"},
		{`triggers: [{name: t, serviceAccount: ci, repository: {ref: images, image: {tags: {include: ["v*"]}}}}]`, ""},
		{`triggers: [{name: t, serviceAccount: ci, repository: {ref: images, image: {tags: {include: ["v[1"]}}}}]`, "spec.triggers[0].repository.image.tags: glob v[1 has a [ with no ]"},
		{`triggers: [{name: t, serviceAccount: ci, repository: {ref: r, push: {}, image: {}}}]`, "spec.triggers[0].repository.image: an oci Repository's"},
		{`triggers: [{name: t, serviceAccount: ci, reportStatus: {enabled: true}, repository: {ref: images, image: {}}}]`, "spec.triggers[0].reportStatus: commit statuses"},
		{`{targets: [{kinds: [component]}], triggers: [{name: t, serviceAccount: ci, target: matchedEntities, repository: {fromTargets: true, image: {}}}]}`, "spec.triggers[0].repository.image: needs repository.ref"},
		{`{targets: [{kinds: [component]}], triggers: [{name: t, serviceAccount: ci, target: matchedEntities, repository: {ref: images, image: {}}}]}`, "spec.triggers[0].target: matchedEntities needs a git change"},
		{`triggers: [{name: t, serviceAccount: ci, event: {types: [service.deployed], entities: {kinds: [component]}}}]`, ""},
		{`{targets: [{kinds: [component]}], triggers: [{name: t, serviceAccount: ci, target: matchedEntities, event: {types: [service.deployed]}}]}`, ""},
		{`triggers: [{name: t, serviceAccount: ci, event: {types: [service.deployed]}}]`, "spec.triggers[0].event.entities: select the entities"},
		{`triggers: [{name: t, serviceAccount: ci, target: matchedEntities, event: {types: [service.deployed]}}]`, "spec.triggers[0].target: matchedEntities needs the Workflow's targets"},
		{`triggers: [{name: t, serviceAccount: ci, reportStatus: {enabled: true}, event: {types: [service.deployed], entities: {kinds: [component]}}}]`, "spec.triggers[0].reportStatus: commit statuses"},
	} {
		spec := c.spec
		if !strings.HasPrefix(spec, "{") {
			spec = "{" + spec + "}"
		}
		spec = "{owner: a, engine: workflow-dagu, workflow: w, " + strings.TrimPrefix(spec, "{")
		_, probs := core.Decode(node(t, "{apiVersion: kigumi/v1, kind: Workflow, metadata: {name: w}, spec: "+spec+"}"))
		switch {
		case c.want == "" && len(probs) > 0:
			t.Errorf("%s: %q", c.spec, probs)
		case c.want != "" && !slices.ContainsFunc(probs, func(p string) bool { return strings.HasPrefix(p, c.want) }):
			t.Errorf("%s: no %q in %q", c.spec, c.want, probs)
		}
	}
}

func TestTriggerDefaults(t *testing.T) {
	ts, probs := catalog.ParseTriggers(map[string]any{"triggers": []any{
		map[string]any{"name": "a", "serviceAccount": "ci", "repository": map[string]any{"ref": "r", "pullRequest": map[string]any{}}},
		map[string]any{"name": "b", "serviceAccount": "ci", "repository": map[string]any{"ref": "r", "push": map[string]any{}, "skipMarkers": "none"}},
		map[string]any{"name": "c", "serviceAccount": "ci", "repository": map[string]any{"ref": "r", "push": map[string]any{}, "skipMarkers": map[string]any{"markers": []any{"[nope]"}}}},
	}})
	if len(probs) > 0 || len(ts) != 3 {
		t.Fatalf("%v %v", ts, probs)
	}
	if got := ts[0].Repository.PullRequestActions(); !slices.Equal(got, []string{"opened", "synchronize", "reopened"}) {
		t.Errorf("actions %v", got)
	}
	if !slices.Equal(ts[0].Repository.Markers(), catalog.DefaultSkipMarkers) || ts[1].Repository.Markers() != nil || !slices.Equal(ts[2].Repository.Markers(), []string{"[nope]"}) {
		t.Errorf("markers %v %v %v", ts[0].Repository.Markers(), ts[1].Repository.Markers(), ts[2].Repository.Markers())
	}
	if ts[1].Repository.PullRequestActions() != nil {
		t.Error("no pullRequest, no actions")
	}
}

// The event types a trigger takes are the schema's and cdevents.v1's.
func TestTriggerEventTypes(t *testing.T) {
	read := func(path string, out any) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err == nil {
			err = yaml.Unmarshal(b, out)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	var kind struct {
		Defs struct {
			Trigger struct {
				Properties struct {
					Event struct {
						Properties struct {
							Types struct {
								Items struct{ Enum []string }
							}
						}
					}
				}
			}
		} `yaml:"$defs"`
	}
	read("kinds/workflow.yml", &kind)
	if got := kind.Defs.Trigger.Properties.Event.Properties.Types.Items.Enum; !slices.Equal(got, catalog.TriggerEventTypes) {
		t.Errorf("the schema takes %v, the parser %v", got, catalog.TriggerEventTypes)
	}
	var contract struct {
		Events []struct{ Type string } `yaml:"x-kigumi-events"`
	}
	read("../capabilities/cdevents.v1/openapi.yml", &contract)
	var got []string
	for _, e := range contract.Events {
		got = append(got, strings.TrimSuffix(strings.TrimPrefix(e.Type, "cdevents."), ".v1"))
	}
	if !slices.Equal(got, catalog.TriggerEventTypes) {
		t.Errorf("cdevents.v1 has %v, a trigger takes %v", got, catalog.TriggerEventTypes)
	}
}
