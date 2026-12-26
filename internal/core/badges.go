package core

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// badgeRef is a badge's plugin/id in config.
var badgeRef = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z][a-z0-9-]{0,31}$`)

// navProblems is what in plugins[].nav has no effect: a nav for a plugin
// without pages or without a label, and a badge no running plugin declares.
// A plugin that is not running is not judged.
func navProblems(refs []config.PluginRef, manifests map[string]*manifest.Manifest) []error {
	var out []error
	for _, ref := range refs {
		if ref.Nav == nil {
			continue
		}
		if m := manifests[ref.Name]; m != nil && !ref.Nav.Hidden {
			switch {
			case m.UI == nil:
				out = append(out, fmt.Errorf("plugin %s: nav is set but the plugin has no pages (no ui in its manifest)", ref.Name))
			case m.UI.Nav == nil && ref.Nav.Label == "":
				out = append(out, fmt.Errorf("plugin %s: nav.label is required: the plugin has no nav entry of its own", ref.Name))
			}
		}
		if err := navBadgeProblem(ref, refs, manifests); err != nil {
			out = append(out, err)
		}
	}
	return out
}

func navBadgeProblem(ref config.PluginRef, refs []config.PluginRef, manifests map[string]*manifest.Manifest) error {
	if ref.Nav.Badge == "" || ref.Nav.Badge == config.NoBadge {
		return nil
	}
	key := "plugins." + ref.Name + ".nav.badge"
	if !badgeRef.MatchString(ref.Nav.Badge) {
		return fmt.Errorf("%s: %q is not %s or a badge as plugin/id", key, ref.Nav.Badge, config.NoBadge)
	}
	plugin, id, _ := strings.Cut(ref.Nav.Badge, "/")
	if !slices.ContainsFunc(refs, func(r config.PluginRef) bool { return r.Name == plugin }) {
		return fmt.Errorf("%s: no plugin %s is configured", key, plugin)
	}
	m := manifests[plugin]
	if m == nil {
		return nil
	}
	decl, ok := m.Badge(id)
	switch {
	case !ok:
		return fmt.Errorf("%s: plugin %s declares no badge %s", key, plugin, id)
	case decl.Scope != manifest.BadgeGlobal:
		return fmt.Errorf("%s: %s is a badge about an entity, for a tab; a nav entry shows a global one", key, ref.Nav.Badge)
	}
	return nil
}
