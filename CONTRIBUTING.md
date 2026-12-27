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
4. Run the checks:

```sh
make test     # formatting, docs and every module's tests
make vet
make smoke    # runs the demo and drives every plugin
make scan     # known vulnerabilities, secrets and insecure code; needs podman or docker
```

`make smoke` needs the ports 8080, 8090 and 5556 free, so stop the demo first.

The file `AGENTS.md` has the layout of the code, the generated files and the rules a change follows.

## Commit

Start the message with a sentence that says what changes, such as "Add server.dataDir". Leave a blank line, then write the reason. Sign your commits: [GitHub's guide](https://docs.github.com/en/authentication/managing-commit-signature-verification) shows how.

If a change needs both repositories, open a pull request in each and link them. The one here is merged first.

## Release

For maintainers. Both repositories have the same version.

1. Check that CI passes on `main` in both.
2. Tag kigumi, such as `git tag -s v1.2.3 -m v1.2.3`, and push the tag. This publishes the image and the command line.
3. When that is done, tag kigumi-plugins with the same version and push it. This publishes the bundle, the plugins and the Helm chart.

A version with a dash, such as `v1.2.3-rc.1`, is marked as a pre-release. The tests and scans run first, and nothing is published when one fails. [Containers](docs/containers.md#check-who-built-an-image) shows how to check the signatures.

## License

kigumi uses the [Apache License 2.0](LICENSE). What you contribute is under the same license.
