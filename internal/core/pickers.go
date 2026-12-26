package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"kigumi.sadman.xyz/kigumi/internal/config"
	"kigumi.sadman.xyz/kigumi/internal/manifest"
	"kigumi.sadman.xyz/kigumi/internal/registry"
)

const pickerCapability = "picker.v1"

// namedPickers is kigumi.yml's named pickers with the defaults for user,
// group and serviceaccount added: the catalog.v1 provider's entity picker,
// when that plugin provides picker.v1 now.
func namedPickers(set map[string]config.Picker, reg *registry.Registry) map[string]config.Picker {
	out := maps.Clone(set)
	if out == nil {
		out = map[string]config.Picker{}
	}
	if catalog, ok := reg.Provider("catalog.v1"); ok && reg.Provides(catalog.Name, pickerCapability) {
		for name, kind := range map[string]string{"user": "User", "group": "Group", "serviceaccount": "ServiceAccount"} {
			if _, ok := out[name]; !ok {
				out[name] = config.Picker{Source: catalog.Name + "/entity", Params: map[string]config.PickerValues{"kind": {kind}}}
			}
		}
	}
	return out
}

// pickerProblems is each named picker whose plugin is running and does not
// provide picker.v1.
func pickerProblems(set map[string]config.Picker, manifests map[string]*manifest.Manifest) []error {
	var out []error
	for _, name := range slices.Sorted(maps.Keys(set)) {
		plugin, _, _ := strings.Cut(set[name].Source, "/")
		if m := manifests[plugin]; m != nil && !slices.Contains(m.Provides, pickerCapability) {
			out = append(out, fmt.Errorf("pickers.%s: plugin %s does not provide %s", name, plugin, pickerCapability))
		}
	}
	return out
}
