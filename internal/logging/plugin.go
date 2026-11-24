package logging

import "context"

type pluginLineKey struct{}

// PluginLine marks ctx as that of a line the plugin named name wrote, as
// against a line core writes about it, so a sink that tells services apart
// can name the plugin as the line's service.
func PluginLine(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, pluginLineKey{}, name)
}

// PluginOf is the plugin whose line ctx is, as PluginLine marked it; "" for
// core's own lines.
func PluginOf(ctx context.Context) string {
	name, _ := ctx.Value(pluginLineKey{}).(string)
	return name
}
