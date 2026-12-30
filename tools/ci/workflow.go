package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// job is one job of the workflow, for one value of each of its matrix's keys.
type job struct {
	id, name string
	env      map[string]string
	services []service
	steps    []step
}

type service struct {
	name, image  string
	env          map[string]string
	port, inside string // on this machine, and in the container
	health       string // a command in the container that says it is ready
}

type step struct {
	run, dir  string
	env       map[string]string
	onFailure bool
}

// makes reports whether a step runs the make target.
func (j job) makes(target string) bool {
	word := regexp.MustCompile(`\bmake\b[^\n&|;]*\b` + regexp.QuoteMeta(target) + `\b`)
	return slices.ContainsFunc(j.steps, func(s step) bool { return word.MatchString(s.run) })
}

type rawJob struct {
	Name     string
	Strategy struct{ Matrix yaml.Node }
	Services map[string]struct {
		Image   string
		Env     map[string]string
		Ports   []string
		Options string
	}
	Env   map[string]string
	Steps []struct {
		Run, Uses, If    string
		WorkingDirectory string `yaml:"working-directory"`
		Env              map[string]string
	}
}

// readJobs reads the jobs of the workflow file, in its order. known has the
// values of the expressions, such as github.sha, that only GitHub knows.
func readJobs(file string, known map[string]string) ([]job, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var w struct{ Jobs yaml.Node }
	if err := yaml.Unmarshal(b, &w); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if len(w.Jobs.Content) == 0 {
		return nil, fmt.Errorf("%s has no jobs", file)
	}
	var out []job
	for i := 0; i < len(w.Jobs.Content); i += 2 {
		id := w.Jobs.Content[i].Value
		var raw rawJob
		if err := w.Jobs.Content[i+1].Decode(&raw); err != nil {
			return nil, fmt.Errorf("%s: job %s: %w", file, id, err)
		}
		rows, err := matrix(raw.Strategy.Matrix)
		if err != nil {
			return nil, fmt.Errorf("%s: job %s: %w", file, id, err)
		}
		for _, row := range rows {
			j, err := raw.job(id, row, known)
			if err != nil {
				return nil, fmt.Errorf("%s: job %s: %w", file, id, err)
			}
			out = append(out, j)
		}
	}
	return out, nil
}

// matrix is every combination of a matrix's values; one without any when
// there is no matrix.
func matrix(n yaml.Node) ([]map[string]string, error) {
	rows := []map[string]string{{}}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i].Value
		var values []string
		if key == "include" || key == "exclude" || n.Content[i+1].Decode(&values) != nil || len(values) == 0 {
			return nil, fmt.Errorf("matrix.%s: only lists of plain values work here", key)
		}
		var next []map[string]string
		for _, row := range rows {
			for _, v := range values {
				more := map[string]string{key: v}
				for k, old := range row {
					more[k] = old
				}
				next = append(next, more)
			}
		}
		rows = next
	}
	return rows, nil
}

var (
	expression = regexp.MustCompile(`\$\{\{\s*(.*?)\s*\}\}`)
	healthCmd  = regexp.MustCompile(`--health-cmd (?:"([^"]*)"|(\S+))`)
)

func (r rawJob) job(id string, row, known map[string]string) (job, error) {
	var errs []error
	fill := func(s string) string {
		return expression.ReplaceAllStringFunc(s, func(m string) string {
			e := expression.FindStringSubmatch(m)[1]
			if v, ok := row[strings.TrimPrefix(e, "matrix.")]; ok && strings.HasPrefix(e, "matrix.") {
				return v
			}
			if v, ok := known[e]; ok {
				return v
			}
			errs = append(errs, fmt.Errorf("tools/ci doesn't know ${{ %s }}: give it a value in main.go", e))
			return ""
		})
	}
	fillAll := func(in map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range in {
			out[k] = fill(v)
		}
		return out
	}
	j := job{id: id, name: id, env: fillAll(r.Env)}
	for _, k := range sortedKeys(row) {
		j.name += " " + row[k]
	}
	for _, name := range sortedKeys(r.Services) {
		s := r.Services[name]
		if len(s.Ports) != 1 {
			return job{}, fmt.Errorf("service %s: give it one port", name)
		}
		port, inside, _ := strings.Cut(s.Ports[0], ":")
		m := healthCmd.FindStringSubmatch(s.Options)
		if m == nil || inside == "" {
			return job{}, fmt.Errorf("service %s needs a port such as 5432:5432 and a --health-cmd", name)
		}
		j.services = append(j.services, service{name: name, image: fill(s.Image), env: fillAll(s.Env), port: port, inside: inside, health: m[1] + m[2]})
	}
	for _, s := range r.Steps {
		// An action sets the machine up, which is up to whoever owns this
		// one; a step with a condition is for the runner's caches.
		if s.Run == "" || s.If != "" && s.If != "failure()" {
			continue
		}
		dir := filepath.Clean(fill(s.WorkingDirectory))
		if !filepath.IsLocal(dir) {
			return job{}, fmt.Errorf("working-directory %q is outside the checkout", dir)
		}
		j.steps = append(j.steps, step{run: fill(s.Run), dir: dir, env: fillAll(s.Env), onFailure: s.If != ""})
	}
	return j, errors.Join(errs...)
}

func sortedKeys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
