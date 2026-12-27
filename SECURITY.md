# Security

## Report a vulnerability

Please don't open a public issue. Report it privately on GitHub: open the repository's **Security** tab and choose **Report a vulnerability**. Only the maintainers can see the report.

Tell us:

- the version, from `kigumi version`
- the plugins involved, and how you run kigumi: the binary, Compose or Kubernetes
- the steps that show the problem, and what someone could do with it

Leave out real passwords, tokens and other people's data. If a secret of yours was exposed, replace it first.

A problem in a plugin goes to the repository the plugin comes from. If you aren't sure which one it is, report it here.

## What happens next

We confirm the problem and tell you what we found. Once a fix is released, we publish an advisory with the affected versions. It names you if you want that.

Please keep the problem private until the fix is out.

## Versions that get fixes

Security fixes go into the latest release. Upgrade to it to get them.

## Run kigumi safely

- [Operations](docs/operations.md) covers running kigumi in production
- [Trusting plugins](docs/operations/trusting-plugins.md) covers what a plugin can do, and how to limit it
- [Permissions](docs/configuration/permissions.md) covers who can do what
