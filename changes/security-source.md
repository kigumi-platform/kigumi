### Added

- **Contracts:** `security-source.v1`, for plugins that tell which security problems tools found in images, services and repositories. A tool can tell them with a webhook that it has scanned something. See [Security problems](../docs/plugins/providing.md#security-problems).
- **Contracts:** `registry.v1` tells which digests belong to one image for several platforms.
- **Contracts:** the annotation `kigumi/project.<plugin>` names an entity's project in a code quality or security tool, when the plugin's rule doesn't fit it.
