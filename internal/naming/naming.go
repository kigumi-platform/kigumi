// Package naming holds the naming rules shared by config and manifest validation.
package naming

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	// PluginName matches valid plugin names.
	PluginName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	// Capability matches valid capability identifiers such as catalog.v1.
	Capability = regexp.MustCompile(`^[a-z][a-z0-9-]*\.v[0-9]+$`)
	// Permission matches permission names (permission.v1) such as
	// catalog.entity.read: dot-separated lowercase segments.
	Permission = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`)
	// DeclaredPermission matches the permissions a plugin declares in its
	// manifest: <area>.<resource>.<verb>, at least three segments, such as
	// catalog.entity.read, so each names what it acts on and how
	// (spec.PermissionVerbs). Core's own plugin.access is the exception.
	DeclaredPermission = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*){2,}$`)
	// ResourceType matches permission.v1 resource types such as
	// catalog-entity.
	ResourceType = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

	// /_cap is reserved because /api/_cap/* is the browser capability route, so
	// the API path of a plugin mounted there would be unreachable.
	reservedPrefixes = []string{"/api", "/_kigumi", "/_cap"}
)

// ReservedPluginName is the caller name core uses for its own capability calls,
// so no plugin may take it.
const ReservedPluginName = "kigumi"

// CheckMount returns "" if m is a valid plugin mount path, else the problem.
func CheckMount(m string) string {
	switch {
	case !strings.HasPrefix(m, "/"):
		return "must start with /"
	case m == "/":
		return "must not be /"
	case strings.HasSuffix(m, "/"):
		return "must not end with /"
	}
	for _, r := range reservedPrefixes {
		if m == r || strings.HasPrefix(m, r+"/") {
			return fmt.Sprintf("must not be on or under reserved prefix %s", r)
		}
	}
	return ""
}
