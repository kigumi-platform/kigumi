// Package spec embeds core's OpenAPI documents: core's own endpoints and the
// contracts of the shared capabilities.
package spec

import "embed"

// FS holds core/openapi.yml and capabilities/<capability>/openapi.yml.
//
//go:embed core/openapi.yml capabilities/*/openapi.yml
var FS embed.FS
