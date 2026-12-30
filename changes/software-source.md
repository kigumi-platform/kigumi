### Added

- **Contracts:** `software-source.v1` tells what software an image or a running service contains, and which versions. Any plugin can provide it, such as from SBOMs. See [providing capabilities](../docs/plugins/providing.md#software).
- **Contracts:** deployments of `deployment-source.v1` can have `images`, and `registry.v1` finds the digest of an image's tag. A Workflow's `spec.deployment.image` names the form field with the image.
- **Icons:** plugins can name the icons `clock` and `upload` for their pages and kinds.
- **Contracts:** a plugin can add an item to an entity's menu with `placement: menu` in `catalog-entity-ui.v1`.
