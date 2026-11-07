// Package spec holds kigumi's contracts as OpenAPI documents: core's own
// endpoints, the plugin protocol every plugin serves and the shared
// capabilities. It is a module of its own so plugins can depend on the
// contracts, and test against them, without depending on core.
package spec

import "embed"

// FS holds core/openapi.yml, plugin/openapi.yml and
// capabilities/<capability>/openapi.yml.
//
//go:embed core/openapi.yml plugin/openapi.yml capabilities/*/openapi.yml
var FS embed.FS
