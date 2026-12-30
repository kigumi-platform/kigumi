# Contributing to kigumi

Issues and pull requests are welcome. Found a security problem? Report it [privately](SECURITY.md) instead.

## Before you start

- **A bug:** open an issue with the steps that show it, what you expected and the output of `kigumi version`.
- **A small fix:** open a pull request.
- **A new feature, or a change to a contract:** open an issue first, so we agree on the design before you write it.

Many ideas fit best in a plugin of their own, which needs no change here. [Writing plugins](docs/plugin-development.md) shows how.

## Set up

You need Go, in the version `go.mod` names, and `make`. The chart's tests also need Helm.

Check out both repositories next to each other. The demo and some tests use the plugins:

```text
kigumi/
kigumi-plugins/
```

Then build kigumi and try it:

```sh
make build    # bin/kigumi
make demo     # every plugin with sample data, http://127.0.0.1:8080
```

## Make a change

1. Make a branch.
2. Change the code, and add a test that fails without your change.
3. Update the docs. The [style guide](docs/STYLE.md) says how we write them.
4. Add a note for the changelog, if people will notice the change. [Notes for the changelog](changes/README.md) shows how.
5. Run the checks:

```sh
make test     # formatting, docs and every module's tests
make vet
make smoke    # runs the demo and drives every plugin
make scan     # known vulnerabilities, secrets and insecure code; needs podman or docker
```

`make smoke` needs the ports 8080, 8090 and 5556 free, so stop the demo first.

Before you push, run what CI runs:

```sh
make ci                      # every job
make ci JOBS="smoke scan"    # some of them, by their id in .github/workflows/ci.yml
```

It takes the jobs from CI's own file. Each one runs in a new clone, with your uncommitted changes and no data from earlier runs. It needs podman or docker, jq, Node.js and Helm.

The file `AGENTS.md` has the layout of the code, the generated files and the rules a change follows.

## Commit

Start the message with a sentence that says what changes, such as "Add server.dataDir". Leave a blank line, then write the reason. Sign your commits: [GitHub's guide](https://docs.github.com/en/authentication/managing-commit-signature-verification) shows how.

If a change needs both repositories, open a pull request in each and link them. The one here is merged first.

## Release

For maintainers. Both repositories have the same version.

1. Check that CI passes on `main` in both.
2. In kigumi-plugins, run [the load test](https://github.com/kigumi-platform/kigumi-plugins/tree/main/examples/load) with 1,000, 10,000 and 50,000 entities. Every goal has to be met. Put the new numbers in [the sizing page](docs/operations/sizing.md).
3. In both, run `make changelog VERSION=1.2.3`. It moves the notes in `changes/` into `CHANGELOG.md`. Read the result, make it easy to follow, and merge it into `main`.
4. In kigumi, run `make release VERSION=1.2.3`. It makes the release's commit and tags, installs them as a user would, and prints two `git push` commands. Run both. This publishes the Go modules, the image and the command line.
5. When that is done, do the same in kigumi-plugins with the same version. This publishes the plugins' Go modules and images, the bundle and the Helm chart.

GitHub keeps the image of a new plugin private until you make it public, once. The release then ends with an error that has the link. Later versions stay public.

The version's part of `CHANGELOG.md` becomes the text of its release on GitHub. The website shows both changelogs on one page.

The commit is on top of `main` but not part of it. On `main`, each `go.mod` uses the folders next to it, so you can change several modules at once. Go can't install a module like that, so the release's commit names the released versions instead. A published version can't be changed: Go keeps it. To fix one, release the next.

`make release-check` tries all this in a temporary folder. CI runs it on every change.

A version with a dash, such as `v1.2.3-rc.1`, is marked as a pre-release. The images of the newest release also get the tag `latest`; a pre-release only while there is nothing else. The tests and scans run first, and nothing is published when one fails. [Containers](docs/containers.md#check-who-built-an-image) shows how to check the signatures.

## License

kigumi uses the [Apache License 2.0](LICENSE). What you contribute is under the same license.
