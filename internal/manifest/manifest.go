// Package manifest defines the document each plugin publishes about itself.
package manifest

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/kigumi/kigumi/internal/naming"
)

// Manifest describes a plugin: identity, capabilities, mount, UI and config schema.
type Manifest struct {
	APIVersion   string         `yaml:"apiVersion" json:"apiVersion"`
	Name         string         `yaml:"name" json:"name"`
	Version      string         `yaml:"version" json:"version"`
	Description  string         `yaml:"description" json:"description,omitempty"`
	Provides     []string       `yaml:"provides" json:"provides,omitempty"`
	Requires     []string       `yaml:"requires" json:"requires,omitempty"`
	Optional     []string       `yaml:"optional" json:"optional,omitempty"`
	Mount        string         `yaml:"mount" json:"mount,omitempty"`
	Runtime      Runtime        `yaml:"runtime" json:"runtime"`
	UI           *UI            `yaml:"ui" json:"ui,omitempty"`
	ConfigSchema map[string]any `yaml:"configSchema" json:"configSchema,omitempty"`
}

// Runtime lists what the plugin needs from its host.
type Runtime struct {
	LocalFS bool `yaml:"localFs" json:"localFs"`
}

// UI describes the plugin's web UI.
type UI struct {
	Entry string `yaml:"entry" json:"entry"`
	Nav   *Nav   `yaml:"nav" json:"nav,omitempty"`
	// Logout is the path under mount that signs the user out on POST. Only the
	// auth.v1 provider's value is used, by /_kigumi/me.
	Logout string `yaml:"logout" json:"logout,omitempty"`
}

// Nav describes the plugin's navigation entry.
type Nav struct {
	Label string `yaml:"label" json:"label"`
	Icon  string `yaml:"icon" json:"icon,omitempty"`
	Order int    `yaml:"order" json:"order"`
}

// Parse decodes a manifest from YAML or JSON (JSON is valid YAML). Unknown keys
// are ignored. A ui block without an entry gets the default entry "/".
func Parse(data []byte) (*Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	if m.UI != nil && m.UI.Entry == "" {
		m.UI.Entry = "/"
	}
	return &m, nil
}

// LoadFile reads and parses a manifest file.
func LoadFile(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("load manifest: %w", err)
	}
	m, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// DefaultMount returns Mount, or "/"+Name when Mount is empty.
func (m *Manifest) DefaultMount() string {
	if m.Mount != "" {
		return m.Mount
	}
	return "/" + m.Name
}

// Validate checks the manifest and returns every problem found, one per line.
func (m *Manifest) Validate() error {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if m.APIVersion != "kigumi/v1" {
		add("apiVersion: must be %q, got %q", "kigumi/v1", m.APIVersion)
	}
	if !naming.PluginName.MatchString(m.Name) {
		add("name: must match %s", naming.PluginName)
	} else if m.Name == naming.ReservedPluginName {
		add("name: %q is reserved for core", m.Name)
	}
	if m.Version == "" {
		add("version: is required")
	}

	provided := map[string]bool{}
	for i, c := range m.Provides {
		if !naming.Capability.MatchString(c) {
			add("provides[%d]: must match %s", i, naming.Capability)
		}
		if provided[c] {
			add("provides[%d]: duplicate capability %q", i, c)
		}
		provided[c] = true
	}
	for i, c := range m.Requires {
		if !naming.Capability.MatchString(c) {
			add("requires[%d]: must match %s", i, naming.Capability)
		}
		if provided[c] {
			add("requires[%d]: %q is in both provides and requires", i, c)
		}
	}
	optional := map[string]bool{}
	for i, c := range m.Optional {
		if !naming.Capability.MatchString(c) {
			add("optional[%d]: must match %s", i, naming.Capability)
		}
		if optional[c] {
			add("optional[%d]: duplicate capability %q", i, c)
		}
		optional[c] = true
		if slices.Contains(m.Requires, c) {
			add("optional[%d]: %q is in both requires and optional", i, c)
		}
		if provided[c] {
			add("optional[%d]: %q is in both provides and optional", i, c)
		}
	}

	if m.Mount != "" {
		if msg := naming.CheckMount(m.Mount); msg != "" {
			add("mount: %s", msg)
		}
	}

	if m.UI != nil {
		if !strings.HasPrefix(m.UI.Entry, "/") {
			add("ui.entry: must start with /")
		}
		if l := m.UI.Logout; l != "" {
			switch {
			case !strings.HasPrefix(l, "/"):
				add("ui.logout: must start with /")
			case strings.ContainsAny(l, "?#"):
				add("ui.logout: must not contain ? or #")
			case l != "/" && slices.ContainsFunc(strings.Split(l[1:], "/"), func(seg string) bool {
				return seg == "" || seg == "." || seg == ".."
			}):
				add("ui.logout: must not contain empty or dot segments")
			}
		}
		if m.UI.Nav != nil && m.UI.Nav.Label == "" {
			add("ui.nav.label: is required")
		}
	}

	if m.ConfigSchema != nil {
		if _, _, err := m.schema(); err != nil {
			add("configSchema: %v", err)
		}
	}

	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "\n"))
	}
	return nil
}
