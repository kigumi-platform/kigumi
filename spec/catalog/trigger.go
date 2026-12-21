package catalog

import (
	"encoding/json"
	"fmt"
	"slices"
)

// Trigger is one of a Workflow's spec.triggers (kinds/workflow.yml): what
// starts its runs when a repository changes. ParseTriggers reads them, so
// the catalog's checks and the plugin that starts the runs read them alike.
type Trigger struct {
	Name           string            `json:"name"`
	ServiceAccount string            `json:"serviceAccount"`
	Repository     TriggerRepository `json:"repository"`
	Target         string            `json:"target,omitempty"`
	FanOut         struct {
		Max int `json:"max,omitempty"`
	} `json:"fanOut,omitzero"`
	Concurrency struct {
		Policy string `json:"policy,omitempty"`
		Key    string `json:"key,omitempty"`
	} `json:"concurrency,omitzero"`
	With         map[string]string `json:"with,omitempty"`
	ReportStatus struct {
		Enabled bool   `json:"enabled"`
		Context string `json:"context,omitempty"`
	} `json:"reportStatus,omitzero"`
}

// TriggerRepository is a trigger's repository and the changes to it that
// start runs.
type TriggerRepository struct {
	Ref         string `json:"ref,omitempty"`
	FromTargets bool   `json:"fromTargets,omitempty"`
	Push        *struct {
		Branches Globs `json:"branches,omitzero"`
		Paths    Globs `json:"paths,omitzero"`
	} `json:"push,omitempty"`
	PullRequest *struct {
		Branches Globs    `json:"branches,omitzero"`
		Paths    Globs    `json:"paths,omitzero"`
		Actions  []string `json:"actions,omitempty"`
		Drafts   string   `json:"drafts,omitempty"`
		Forks    string   `json:"forks,omitempty"`
	} `json:"pullRequest,omitempty"`
	Tag *struct {
		Tags Globs `json:"tags,omitzero"`
	} `json:"tag,omitempty"`
	OnUnknownPaths string `json:"onUnknownPaths,omitempty"`
	// SkipMarkers is default, none or {markers: [...]}; Markers answers
	// what it means.
	SkipMarkers any `json:"skipMarkers,omitempty"`
}

// DefaultSkipMarkers are the commit message markers that skip a trigger's
// run unless it says otherwise.
var DefaultSkipMarkers = []string{"[skip ci]", "[ci skip]", "***NO_CI***"}

// Markers are the commit message markers that skip the trigger's runs.
func (r TriggerRepository) Markers() []string {
	switch m := r.SkipMarkers.(type) {
	case nil:
		return DefaultSkipMarkers
	case string:
		if m == "none" {
			return nil
		}
		return DefaultSkipMarkers
	case map[string]any:
		var out []string
		list, _ := m["markers"].([]any)
		for _, v := range list {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return DefaultSkipMarkers
}

// PullRequestActions are the pull request actions that start the
// trigger's runs, its own or the default.
func (r TriggerRepository) PullRequestActions() []string {
	if r.PullRequest == nil {
		return nil
	}
	if len(r.PullRequest.Actions) > 0 {
		return r.PullRequest.Actions
	}
	return []string{"opened", "synchronize", "reopened"}
}

// ParseTriggers reads a Workflow spec's triggers, with what is wrong with
// them beyond the schema. A trigger with a problem is left out, so nothing
// starts runs from a trigger its readers would read differently.
func ParseTriggers(spec map[string]any) ([]Trigger, []string) {
	raw, ok := spec["triggers"].([]any)
	if !ok {
		return nil, nil
	}
	var (
		out   []Trigger
		probs []string
		names = map[string]bool{}
	)
	_, hasTargets := spec["targets"]
	for i, r := range raw {
		at := fmt.Sprintf("spec.triggers[%d]", i)
		var t Trigger
		b, err := json.Marshal(r)
		if err == nil {
			err = json.Unmarshal(b, &t)
		}
		if err != nil {
			probs = append(probs, fmt.Sprintf("%s: %v", at, err))
			continue
		}
		var bad []string
		if names[t.Name] {
			bad = append(bad, fmt.Sprintf("%s.name: %s is the name of another trigger of the Workflow", at, t.Name))
		}
		names[t.Name] = true
		rp := t.Repository
		if rp.FromTargets {
			if !hasTargets {
				bad = append(bad, at+".repository.fromTargets: the Workflow has no targets to take repositories from")
			}
			if t.Target != "matchedEntities" {
				bad = append(bad, at+".repository.fromTargets: needs target: matchedEntities, so each run is for the entity whose folder changed")
			}
		}
		if t.Target == "matchedEntities" && !hasTargets {
			bad = append(bad, at+".target: matchedEntities needs the Workflow's targets")
		}
		globs := map[string]Globs{}
		if p := rp.Push; p != nil {
			globs["push.branches"], globs["push.paths"] = p.Branches, p.Paths
		}
		if p := rp.PullRequest; p != nil {
			globs["pullRequest.branches"], globs["pullRequest.paths"] = p.Branches, p.Paths
		}
		if p := rp.Tag; p != nil {
			globs["tag.tags"] = p.Tags
		}
		keys := make([]string, 0, len(globs))
		for k := range globs {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if err := globs[k].Check(); err != nil {
				bad = append(bad, fmt.Sprintf("%s.repository.%s: %v", at, k, err))
			}
		}
		if len(bad) > 0 {
			probs = append(probs, bad...)
			continue
		}
		out = append(out, t)
	}
	return out, probs
}

func checkWorkflow(spec map[string]any) []string {
	_, probs := ParseTriggers(spec)
	return probs
}
