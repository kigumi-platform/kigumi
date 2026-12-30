# Working on kigumi core

Instructions for anyone starting work in this repository. Read this first; the docs it links are the detail.

## What this is

kigumi is a plugin-first internal developer platform. This repository is the **core**: one Go binary that runs plugins, routes traffic to them, signs who the caller is, and proxies calls between plugins by capability. Everything else (sign-in, catalog, workflows, UI) is a plugin in the `kigumi-plugins` repository, checked out next to this one as `../kigumi-plugins`.

## Layout

| Path | What is there |
|---|---|
| `cmd/kigumi` | The CLI, `kigumi run` and `kigumi dev`. `cmd/kigumi/starter` is the plugin `kigumi plugins new` writes |
| `internal/` | Core: server, routing, identity, plugin supervision, events, sessions. `internal/dev` watches and builds for `kigumi dev` |
| `spec/` | Its own Go module: the contracts. `spec/core`, `spec/plugin` and `spec/capabilities/*` are OpenAPI files; `spec/catalog` holds the entity kinds and their schemas |
| `monitoring/` | Its own Go module: dashboards and alerts |
| `charts/` | The Helm chart, `charts/kigumi`, and its tests, which need helm. `values.yaml` makes the values table of `docs/kubernetes.md`, and `charts/kigumi/files` holds copies from `monitoring/`: `go test ./charts -update` writes both |
| `docs/` | Human docs, `docs/plugins/` for plugin authors. Some are generated (see below) |
| `changes/` | Notes for the next version of `CHANGELOG.md`. `changes/README.md` says how to write one |
| `tools/` | Checks `make test` runs, such as `tools/docslint`; `tools/changelog`, which keeps both repositories' changelogs; `tools/scan.sh`, the security scans of both repositories; `tools/ci`, which runs CI's jobs here |
| `.github/workflows` | CI, and the release a version tag starts. Actions are pinned by commit |
| `.github/actions/go` | Sets up Go in CI, with a cache of its own for each job. Only `main` saves it |
| `e2e/` | End-to-end test |
| `examples/` | A commented example config, `examples/kigumi.yml` |

## Commands

```sh
make build     # bin/kigumi
make test      # gofmt and docs checks, then every module's tests (core, spec, monitoring)
make docs-lint # links, and docs that are hard to read; docs/STYLE.md says what counts
make vet
make demo      # the full demo from ../kigumi-plugins, http://127.0.0.1:8080
make smoke     # the demo driven end to end; must print "smoke: ok" (needs ports 8080, 8090 and 5556 free)
make ci        # CI's own jobs, each in a new clone with empty data; run it before a push. JOBS="smoke scan" for some (podman or docker)
make scan      # known vulnerabilities, secrets in the history and insecure code, as CI does (podman or docker)
make scan-image IMAGE=<image>  # the same for an image built here
make dist      # the command line for every system, as a release has it
make changes-check  # the notes in changes/; with SINCE=<commit>, that every commit after it has one
make release-check  # a release dry run: go install must work on it
make image     # core's container image for this machine (docker buildx, else podman); see docs/containers.md
```

- Tests live in three modules; `go test ./...` at the root does not reach `spec/` or `monitoring/`. Use `make test`.
- `e2e/portal_test.go` follows docs/getting-started.md and docs/plugins/tutorial.md word for word, the tutorial with `kigumi plugins new` and `kigumi dev`. It needs `../kigumi-plugins`, or `KIGUMI_PLUGINS` in a worktree, and is skipped without.
- Judge test results by exit code, not by grepping output.
- Generated docs: `docs/catalog-entities.md` and the pages in `docs/catalog-entities/` are built from the entity schemas and the text in `spec/catalog/readme_test.go`; run `go test ./catalog -update` in `spec/` after changing either. `docs/audit-events.md` is built from `spec/audit` and the contracts' audit keywords; run `go test -run TestAuditReference -update` in `spec/`. `docs/plugins/contracts.md` is built from the contracts: `go test -run TestContractsPage -update` in `spec/`. Commit the result. Never hand-edit a generated file.
- A new contract operation that is not a GET needs `x-kigumi-audit` or `x-kigumi-audit-exempt` (see docs/plugins/audit.md).

## Rules

- **Keep this file current.** Change it in the same commit as the commands, layout or rules it describes; `make test` fails when it names a make target, path or file that no longer exists.

- **Contracts only grow.** Changes to OpenAPI files, manifests, schemas and host APIs are additive. No renames, no `v2`; plugins detect features instead of checking versions.
- **No drift.** When code and docs (or two lists) must agree, there is a test that fails when they don't. Add one when you add such a pair.
- **Keywords are prefixed.** kigumi's own schema and OpenAPI extensions are `x-kigumi-*`; annotations are `kigumi/...`.
- **Secure by default.** Default deny, fail closed, no secrets in logs, events or status.
- **Errors read like a product.** Core's error messages reach people on plugin pages: "plugin catalog timed out", not "did not answer in time". Exact for developers (`limit is 1 to 200`), but no tools that "say" or "know" things, no hedging. `TestUIText` in `cmd/kigumi` fails on the phrases this rules out.
- **Machine times are UTC.** API answers, audit events, events and logs are RFC 3339 in UTC. kigumi.yml's `timezone` is only for text people read (docs/time-zones.md); it never sets the process zone. `TestTimezoneOnlyForPeople` holds it.
- **Format:** `gofmt` is enforced by `make test`.
- **Docs are for humans:** follow docs/STYLE.md. A new rule goes in the section where its reader looks for it, not on the end of a paragraph. `make docs-lint` fails on text that got harder to read, and on a page that is not in the menu, `mkdocs.yml`.
- **Changes people notice have a note** in `changes/`, in the same commit. When nobody would notice, the commit message has the line `Changelog: none`. CI checks each commit.
- **Say what kigumi supports,** never that it is "compliant" or "certified": auditors certify organisations, not software. Tests in `cmd/kigumi` hold it, and check that the commands `docs/compliance.md`, `docs/operations.md` and `docs/operations/` give exist with their flags.

## Git

- Work in a worktree under `.worktrees/<name>`, never in the main checkout.
- Commit messages: an imperative sentence saying what changes, then a blank line and a body explaining why. Not Conventional Commits. Commits are signed.
- Commits name only the people who made them: no co-author or attribution lines for tools.
- Design plans are discussed, not committed: nothing under `docs/plans` goes into commits.
- Core and plugin changes that depend on each other: commit core first.
