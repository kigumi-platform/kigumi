# Changelog

What changed in each version of kigumi core: the server, the command line, the contracts and the Helm chart. The plugins have the same versions and a changelog of their own. The website has [both changelogs on one page](https://kigumi.sadman.xyz/docs/changelog/).

**Before you upgrade,** read "Action needed" in every version after yours. Until v0.1.0, any version can change config and contracts.

## v0.1.0-alpha.4 - 2026-12-28

### Added

- `kigumi dev` runs your portal while you write plugins. It builds and restarts a plugin when you save it, applies `kigumi.yml`, and shows build errors on open pages. See [Build a plugin for your portal](docs/plugins/tutorial.md).
- `kigumi plugins new` writes a small working plugin with a page, a manifest and a test.
- The [sizing page](docs/operations/sizing.md) has the CPU and memory kigumi needs with 1,000, 10,000 and 50,000 entities, measured with a load test.
- A permission plugin can name the rules behind an answer, so the catalog can keep answers until those rules change. The fields are optional: other permission plugins work as before.

### Fixed

- Large batches of permission checks are split by size as well as by count.

## v0.1.0-alpha.3 - 2026-12-28

### Added

- Images also get the tag `latest`: the newest version, or the newest pre-release while there is nothing else.

### Changed

- The docs install the published release with `go install`, the Helm chart or the images, so you no longer have to build kigumi to try it.

## v0.1.0-alpha.2 - 2026-12-28

No changes in core. It completes the first release: the plugins' images and the Helm chart are published from this version on.

## v0.1.0-alpha.1 - 2026-12-28

The first public release.

### Added

- **Plugins as separate processes,** in any language. Core starts, checks and restarts them, or connects to ones that run elsewhere. You can add, remove and reload them while kigumi runs.
- **One file, `kigumi.yml`,** with a JSON Schema for your editor, `kigumi validate`, and environment variables that override any setting.
- **Versioned contracts** between plugins, written in OpenAPI. Any plugin that keeps a contract can replace another.
- **Signed identity on every request.** Permissions deny by default, plugins have identities of their own, and UI extensions are sandboxed.
- **A command line** to sign in, search and check the catalog, start and approve workflows, and read the audit trail.
- **Events** between plugins and to open pages, so changes show without a reload.
- **High availability** with several replicas and PostgreSQL, or SQLite for a single one. `kigumi db` moves, exports and imports the records.
- **An audit log** that is signed, with OCSF fields and rules for privacy.
- **Metrics, traces and logs** with Prometheus and OpenTelemetry, with dashboards and alerts.
- **Signed images** for amd64 and arm64, and archives of the command line.
