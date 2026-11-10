package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// schema prints the JSON Schema of kigumi.yml. With a config (-c, or
// kigumi.yml when it exists), each managed plugin's config is checked
// against the configSchema of the plugin.yml next to its binary, under the
// configured name. It reads the config's plugin names and paths only, so it
// needs none of the ${VAR}s set.
func schema(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("schema", flag.ContinueOnError)
	path := flags.String("c", "", "config file whose plugins' configSchemas to add (default kigumi.yml, when it exists)")
	if !parseFlags(flags, args, stderr) {
		return 2
	}
	cfgPath := *path
	if cfgPath == "" {
		if _, err := os.Stat(defaultConfig); err == nil {
			cfgPath = defaultConfig
		}
	}
	configSchemas := map[string]map[string]any{}
	if cfgPath != "" {
		var err error
		if configSchemas, err = pluginConfigSchemas(cfgPath, stderr); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(config.WithPluginConfigs(config.Schema(), configSchemas)); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

// pluginConfigSchemas maps each managed plugin of the config at path to the
// configSchema in its plugin.yml, noting on stderr those it cannot read.
func pluginConfigSchemas(path string, stderr io.Writer) (map[string]map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config: %w", err)
	}
	var doc struct {
		Plugins []struct {
			Name string `yaml:"name"`
			Run  string `yaml:"run"`
		} `yaml:"plugins"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	dir := filepath.Dir(path)
	out := map[string]map[string]any{}
	for _, p := range doc.Plugins {
		if p.Name == "" || p.Run == "" {
			continue // external plugins have no plugin.yml here
		}
		run := p.Run
		if !filepath.IsAbs(run) {
			run = filepath.Join(dir, run)
		}
		m, err := manifest.LoadFile(filepath.Join(filepath.Dir(run), "plugin.yml"))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			fmt.Fprintf(stderr, "note: no plugin.yml for %s; its config is not checked\n", p.Name)
		case err != nil:
			return nil, fmt.Errorf("plugin %s: %w", p.Name, err)
		case m.ConfigSchema != nil:
			out[p.Name] = m.ConfigSchema
		}
	}
	return out, nil
}
