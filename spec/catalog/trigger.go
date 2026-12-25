package catalog

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"
)

// Trigger is one of a Workflow's spec.triggers (kinds/workflow.yml): what
// starts its runs when a repository changes, another Workflow's run ends or
// a tool sends a delivery event. ParseTriggers reads them, so
// the catalog's checks and the plugin that starts the runs read them alike.
type Trigger struct {
	Name           string            `json:"name"`
	ServiceAccount string            `json:"serviceAccount"`
	Repository     TriggerRepository `json:"repository,omitzero"`
	WorkflowRun    *struct {
		Workflow string   `json:"workflow"`
		Statuses []string `json:"statuses,omitempty"`
	} `json:"workflowRun,omitempty"`
	Event     *TriggerEvent `json:"event,omitempty"`
	When      string        `json:"when,omitempty"`
	Debounce  string        `json:"debounce,omitempty"`
	RateLimit struct {
		PerMinute int `json:"perMinute,omitempty"`
	} `json:"rateLimit,omitzero"`
	Target string `json:"target,omitempty"`
	FanOut struct {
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
		Labels   Globs    `json:"labels,omitzero"`
		Actions  []string `json:"actions,omitempty"`
		Drafts   string   `json:"drafts,omitempty"`
		Forks    string   `json:"forks,omitempty"`
	} `json:"pullRequest,omitempty"`
	Tag *struct {
		Tags Globs `json:"tags,omitzero"`
	} `json:"tag,omitempty"`
	Image *struct {
		Tags Globs `json:"tags,omitzero"`
	} `json:"image,omitempty"`
	OnUnknownPaths string `json:"onUnknownPaths,omitempty"`
	// SkipMarkers is default, none or {markers: [...]}; Markers answers
	// what it means.
	SkipMarkers any `json:"skipMarkers,omitempty"`
}

// TriggerEvent is the delivery events that start a trigger's runs.
type TriggerEvent struct {
	Types []string `json:"types"`
	// Entities is an entity selector, nil when the Workflow's targets
	// select the entities.
	Entities json.RawMessage `json:"entities,omitempty"`
}

// TriggerEventTypes are the event types a trigger's event takes: those of
// cdevents.v1, without their cdevents. and version.
var TriggerEventTypes = []string{"pipelinerun.finished", "taskrun.finished", "change.merged", "artifact.published",
	"service.deployed", "testsuiterun.finished", "incident.detected", "incident.resolved"}

// DefaultRateLimit is the most runs a trigger starts in a minute unless
// it says otherwise.
const DefaultRateLimit = 30

// PerMinute is the most runs the trigger starts in a minute.
func (t Trigger) PerMinute() int {
	if t.RateLimit.PerMinute > 0 {
		return t.RateLimit.PerMinute
	}
	return DefaultRateLimit
}

// DebounceWindow is how long the trigger waits after a change, 0 for not
// at all.
func (t Trigger) DebounceWindow() time.Duration {
	if t.Debounce == "" {
		return 0
	}
	n, err := strconv.Atoi(t.Debounce[:len(t.Debounce)-1])
	if err != nil {
		return 0
	}
	if t.Debounce[len(t.Debounce)-1] == 'm' {
		return time.Duration(n) * time.Minute
	}
	return time.Duration(n) * time.Second
}

// RunStatuses are how a followed run must end to start the trigger's.
func (t Trigger) RunStatuses() []string {
	if t.WorkflowRun == nil {
		return nil
	}
	if len(t.WorkflowRun.Statuses) > 0 {
		return t.WorkflowRun.Statuses
	}
	return []string{"succeeded"}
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
		if d := t.DebounceWindow(); t.Debounce != "" && (d < 5*time.Second || d > time.Hour) {
			bad = append(bad, at+".debounce: "+t.Debounce+" is not 5s to 1h")
		}
		if t.WorkflowRun != nil && t.Target == "matchedEntities" {
			bad = append(bad, at+".target: matchedEntities needs a repository change; a workflowRun trigger starts one run")
		}
		if ev := t.Event; ev != nil {
			if len(ev.Entities) == 0 && t.Target != "matchedEntities" {
				bad = append(bad, at+".event.entities: select the entities whose events start runs, or use target: matchedEntities to take them from the Workflow's targets")
			}
			if t.ReportStatus.Enabled {
				bad = append(bad, at+".reportStatus: commit statuses are a git change's; a delivery event has no commit of its own")
			}
		}
		if rp.Image != nil {
			switch {
			case rp.Push != nil || rp.PullRequest != nil || rp.Tag != nil:
				bad = append(bad, at+".repository.image: an oci Repository's; push, pullRequest and tag are a git one's, so not with them")
			case rp.Ref == "":
				bad = append(bad, at+".repository.image: needs repository.ref, the oci Repository")
			case t.Target == "matchedEntities":
				bad = append(bad, at+".target: matchedEntities needs a git change; an image trigger starts one run")
			}
			if t.ReportStatus.Enabled {
				bad = append(bad, at+".reportStatus: commit statuses are a git change's; an image has no commit")
			}
		}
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
			globs["pullRequest.branches"], globs["pullRequest.paths"], globs["pullRequest.labels"] = p.Branches, p.Paths, p.Labels
		}
		if p := rp.Tag; p != nil {
			globs["tag.tags"] = p.Tags
		}
		if p := rp.Image; p != nil {
			globs["image.tags"] = p.Tags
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
