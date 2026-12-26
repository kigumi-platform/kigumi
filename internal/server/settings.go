package server

import "kigumi.sadman.xyz/kigumi/internal/config"

// PluginSettings is what kigumi.yml says of the plugins, by plugin name. A
// reload makes a new one and swaps it whole; it is never changed in place.
type PluginSettings struct {
	// IdentityPrefixes are the auth plugins' identity prefixes; plugins
	// without one are left out.
	IdentityPrefixes IdentityPrefixes
	// BoundAccounts maps a plugin to the service account it may act as
	// (plugins[].serviceAccount), AssumeAccounts is the set of plugins that
	// may also assume each account whose entity names them.
	BoundAccounts  map[string]string
	AssumeAccounts map[string]bool
	// ExportEvents is the set of plugins that may hear every event of a
	// type that may leave kigumi (plugins[].exportEvents).
	ExportEvents map[string]bool
	// Delegation is plugins[].delegation: what each takes of a capability's
	// contract permissions for people, within its manifest's delegation
	// (see delegation.go). DelegationDeclared is permissions.delegation:
	// declared: a capability neither names takes none, rather than all.
	Delegation         map[string]map[string][]string
	DelegationDeclared bool
	// Metrics is plugins[].telemetry.metrics: whose metrics core reads.
	Metrics map[string]*config.PluginMetrics
}

// FixedSettings is settings that never change.
func FixedSettings(s PluginSettings) func() *PluginSettings {
	return func() *PluginSettings { return &s }
}

var noSettings PluginSettings

func settingsOf(live func() *PluginSettings) *PluginSettings {
	if live == nil {
		return &noSettings
	}
	return live()
}
