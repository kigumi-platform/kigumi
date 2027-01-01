# Changelog

What changed in each version of kigumi core: the server, the command line, the contracts and the Helm chart. The plugins have the same versions and a changelog of their own. The website has [both changelogs on one page](https://kigumi.sadman.xyz/docs/changelog/).

**Before you upgrade,** read "Action needed" in every version after yours. Until v0.1.0, any version can change config and contracts.

## v0.1.0-alpha.8 - 2027-01-01

### Added

- **Command line:** states and errors have color on a terminal. `--color always` or `never` decides for any command, and `NO_COLOR` turns it off. Files, pipes and `--json` stay as they are.
- **Command line:** press Tab to complete commands, flags, plugins and entities in bash, zsh, fish and PowerShell 7. `kigumi completion` prints the script, and [the guide](docs/cli.md#complete-commands-with-tab) says where it goes.
- **Command line:** `kigumi security show`, `list` and `problem` tell what to fix first, how a team stands, and who has a CVE. `kigumi sec` is short for it. They need the security plugin. See [the guide](docs/cli.md#see-what-to-fix-first).
- **Command line:** `ev` and `pl` are short for `event` and `plugin`.
- **Contracts:** a badge has a `subject` and an `icon`, such as Security and a shield. Pages show the icon beside an entity's title, where nothing else tells what the badge is about.
- **Contracts:** the plugin test suite fails an entity badge without them, a text that starts with a small letter, and a label that repeats the subject.
- **Contracts:** plugins, links and kinds can use the icon `user-check`.
- **Contracts:** `security-source.v1`, for plugins that tell which security problems tools found in images, services and repositories. A tool can tell them with a webhook that it has scanned something. See [Security problems](docs/plugins/providing.md#security-problems).
- **Contracts:** `registry.v1` tells which digests belong to one image for several platforms.
- **Contracts:** the annotation `kigumi/project.<plugin>` names an entity's project in a code quality or security tool, when the plugin's rule doesn't fit it.

### Changed

- **Command line:** `kigumi plugin` with a wrong name shows the help of the plugin commands only, and `kigumi workflow run --help` works.

### Fixed

- **Command line:** flags work after names too, as in `kigumi plugin status catalog --json`.
- **Core:** plugins stop when core is killed or runs out of memory. Before, they stayed, kept their records locked, and kigumi could not start again. [What happens when core is killed](docs/operations/failures.md#core-is-killed) has the details.

## v0.1.0-alpha.7 - 2026-12-31

### Added

- **`kigumi end-of-life`:** `show` tells until when an entity's software is supported, and `list` what is out of support across the company. See [the command line](docs/cli.md#see-what-is-out-of-support).
- **Command line:** short forms for commands, such as `kigumi eol` for `kigumi end-of-life` and `kigumi wf` for `kigumi workflow`. See [the list](docs/cli.md#the-kigumi-command-line).
- **Contracts:** `software-source.v1` tells what software an image or a running service contains, and which versions. Any plugin can provide it, such as from SBOMs. See [providing capabilities](docs/plugins/providing.md#software).
- **Contracts:** deployments of `deployment-source.v1` can have `images`, and `registry.v1` finds the digest of an image's tag. A Workflow's `spec.deployment.image` names the form field with the image.
- **Contracts:** a plugin can add an item to an entity's menu with `placement: menu` in `catalog-entity-ui.v1`.
- **Icons:** plugins can name the icons `clock` and `upload` for their pages and kinds.

### Changed

- **Command line:** `kigumi plugins` is now `kigumi plugin`, and `kigumi events` is `kigumi event`, so that every command is in the singular. The old names still work.

## v0.1.0-alpha.6 - 2026-12-30

### Added

- **Command line:** `kigumi scorecard show` lists an entity's levels, and `kigumi scorecard explain` tells why its checks fail. See [the command line](docs/cli.md#look-at-scorecards).
- **Contracts:** `fact-source.v1` lets a plugin offer facts about entities, such as when a service was last deployed, for scorecards to use. See [its guide](docs/plugins/providing.md#facts-about-entities).
- **Contracts:** `scorecard.v1` answers the company's scorecards with their levels and checks, how an entity does on each, when that changed, and what the entity needs for the next level. The event `scorecard.result.changed.v1` tells of changed results, and can also leave kigumi.
- **Contracts:** `catalog.v1` lists every entity of some kinds in short, with its title, its owner and what it is inside, for pages that count and group them.
- **Contracts:** a badge can have a named colour, such as gold, for a level. See [the badge fields](docs/plugins/badges.md).
- **Contracts:** a plugin can answer 503 when asked for its entity tabs and cards in `catalog-entity-ui.v1`, until it can work them out. The catalog keeps the ones it has.

### Fixed

- **Live updates:** a page or plugin that falls behind in a burst of events gets those it missed when it comes back. It could miss some without knowing.

## v0.1.0-alpha.5 - 2026-12-29

### Action needed

- **Images:** tags start with `v`, as versions do everywhere else: `ghcr.io/kigumi-platform/kigumi:v0.1.0-alpha.5`. Change the tag where you name one. Older images keep their tags, and Helm chart versions still have no `v`.

### Added

- **Contracts:** a deployment source can tell whether what is live is what git asks for, with the optional `sync` in `deployment-source.v1`.
- **Contracts:** the annotation `kigumi/app.<plugin>` names an entity's application in a deploy tool, when it differs from the entity's name.

### Changed

- **Command line:** `kigumi version` prints a release as `v0.1.0-alpha.5`.

### Fixed

- **High availability:** with PostgreSQL, requests no longer save the person who makes them each time, and rechecking a sign-in only tells the other replicas what changed. With many people or a slow disk, pages took seconds or failed.
- **Permissions:** the decisions behind a page are written to the audit log together. On a slow disk, people's first pages could fail when many arrived at once.

## v0.1.0-alpha.4 - 2026-12-28

### Added

- **Command line:** `kigumi dev` runs your portal while you write plugins. It builds and restarts a plugin when you save it, applies `kigumi.yml`, and shows build errors on open pages. See [Build a plugin for your portal](docs/plugins/tutorial.md).
- **Command line:** `kigumi plugins new` writes a small working plugin with a page, a manifest and a test.
- **Contracts:** a permission plugin can name the rules behind an answer, so the catalog can keep answers until those rules change. The fields are optional: other permission plugins work as before.
- **Docs:** the [sizing page](docs/operations/sizing.md) has the CPU and memory kigumi needs with 1,000, 10,000 and 50,000 entities, measured with a load test.

### Fixed

- **Permissions:** large batches of checks are split by size as well as by count.

## v0.1.0-alpha.3 - 2026-12-28

### Added

- **Images:** they also get the tag `latest`: the newest version, or the newest pre-release while there is nothing else.

### Changed

- **Docs:** they install the published release with `go install`, the Helm chart or the images, so you no longer have to build kigumi to try it.

## v0.1.0-alpha.2 - 2026-12-28

No changes in core. It completes the first release: the plugins' images and the Helm chart are published from this version on.

## v0.1.0-alpha.1 - 2026-12-28

The first public release.

### Added

- **Audit log:** it is signed, with OCSF fields and rules for privacy.
- **Command line:** sign in, search and check the catalog, start and approve workflows, and read the audit trail.
- **Configuration:** one file, `kigumi.yml`, with a JSON Schema for your editor and `kigumi validate`. Environment variables override any setting.
- **Contracts:** plugins talk through versioned contracts, written in OpenAPI. Any plugin that keeps a contract can replace another.
- **Events:** they go between plugins and to open pages, so changes show without a reload.
- **High availability:** run several replicas with PostgreSQL, or a single one with SQLite. `kigumi db` moves, exports and imports the records.
- **Images:** they are signed, for amd64 and arm64. So are the archives of the command line.
- **Observability:** metrics, traces and logs with Prometheus and OpenTelemetry, with dashboards and alerts.
- **Plugins:** they are separate processes, in any language. Core starts, checks and restarts them, or connects to ones that run elsewhere. You can add, remove and reload them while kigumi runs.
- **Security:** every request has a signed identity, and plugins have identities of their own. Permissions deny by default, and UI extensions are sandboxed.
