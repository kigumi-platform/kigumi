package core

import (
	"fmt"
	"regexp"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
)

// badgeRef is a badge's plugin/id in config.
var badgeRef = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z][a-z0-9-]{0,31}$`)

// checkNavBadges checks each plugin's nav.badge: none, or plugin/id of a
// global badge a configured plugin declares (manifest badges), so a typo
// stops kigumi starting rather than quietly showing no badge.
func checkNavBadges(refs []config.PluginRef, byName map[string]*booted) error {
	for _, ref := range refs {
		if ref.Nav == nil || ref.Nav.Badge == "" || ref.Nav.Badge == config.NoBadge {
			continue
		}
		key := "plugins." + ref.Name + ".nav.badge"
		if !badgeRef.MatchString(ref.Nav.Badge) {
			return fmt.Errorf("%s: %q is not %s or a badge as plugin/id", key, ref.Nav.Badge, config.NoBadge)
		}
		plugin, id, _ := strings.Cut(ref.Nav.Badge, "/")
		b := byName[plugin]
		if b == nil {
			return fmt.Errorf("%s: no plugin %s is configured", key, plugin)
		}
		decl, ok := b.m.Badge(id)
		switch {
		case !ok:
			return fmt.Errorf("%s: plugin %s declares no badge %s", key, plugin, id)
		case decl.Scope != manifest.BadgeGlobal:
			return fmt.Errorf("%s: %s is a badge about an entity, for a tab; a nav entry shows a global one", key, ref.Nav.Badge)
		}
	}
	return nil
}
