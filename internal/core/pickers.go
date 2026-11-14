package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/graph"
)

const pickerCapability = "picker.v1"

// namedPickers is kigumi.yml's named pickers, each source's plugin checked to
// provide picker.v1, with the defaults for user, group and serviceaccount
// added: the
// catalog.v1 provider's entity picker, when that plugin provides picker.v1.
func namedPickers(set map[string]config.Picker, byName map[string]*booted, g *graph.Graph) (map[string]config.Picker, error) {
	out := maps.Clone(set)
	if out == nil {
		out = map[string]config.Picker{}
	}
	for _, name := range slices.Sorted(maps.Keys(set)) {
		plugin, _, _ := strings.Cut(set[name].Source, "/")
		if b := byName[plugin]; b == nil || !slices.Contains(b.m.Provides, pickerCapability) {
			return nil, fmt.Errorf("pickers.%s: plugin %s does not provide %s", name, plugin, pickerCapability)
		}
	}
	if catalog, ok := g.Providers["catalog.v1"]; ok && slices.Contains(byName[catalog].m.Provides, pickerCapability) {
		for name, kind := range map[string]string{"user": "User", "group": "Group", "serviceaccount": "ServiceAccount"} {
			if _, ok := out[name]; !ok {
				out[name] = config.Picker{Source: catalog + "/entity", Params: map[string]config.PickerValues{"kind": {kind}}}
			}
		}
	}
	return out, nil
}
