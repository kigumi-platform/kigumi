### Action needed

- **Images:** tags start with `v`, as versions do everywhere else: `ghcr.io/kigumi-platform/kigumi:v0.1.0-alpha.5`. Change the tag where you name one. Older images keep their tags, and Helm chart versions still have no `v`.

### Changed

- **Command line:** `kigumi version` prints a release as `v0.1.0-alpha.5`.
