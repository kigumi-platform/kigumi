package spec

// PermissionVerbs are the verbs permissions end in: a plugin's permission is
// <area>.<resource>.<verb>, such as catalog.entity.read or
// workflow.run.start, as Grafana's are resource:action, so people read every
// plugin's alike. manage includes read. Plugins may need another verb; the
// first-party ones keep to these, and plugintest fails a plugin that does
// not.
var PermissionVerbs = []string{"read", "discover", "create", "update", "delete", "manage", "start", "stop"}
