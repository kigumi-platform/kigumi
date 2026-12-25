# Getting started

Build your own portal, from an empty folder. In about fifteen minutes you have people signing in, a catalog of what your teams run, and rules for who sees what.

Just want to look around first? [Run the demo](../README.md#try-it): one command, every plugin, sample data.

## Before you start

You need Go 1.27 or newer, git and `make`. Check out kigumi and [kigumi-plugins](https://kigumi.sadman.xyz/kigumi-plugins) side by side, and make a folder for your portal next to them:

```text
kigumi/
kigumi-plugins/
my-portal/        your config and data
```

Build kigumi and the five plugins this guide uses. Run this from the folder that holds all three:

```sh
make -C kigumi build
make -C kigumi-plugins build/auth-basic build/ui-shell build/catalog build/catalog-source-fs build/permission-rbac
```

Run everything after this from `my-portal`.

## 1. Let people sign in

kigumi itself has no sign-in, no pages and no catalog. Each of those is a plugin, and you choose which ones you want in one file. Save this as `my-portal/kigumi.yml`:

```yaml
apiVersion: kigumi/v1
server:
  listen: 127.0.0.1:8080
plugins:
  - name: auth-basic
    run: ../kigumi-plugins/auth-basic/bin/auth-basic
    trustRoot: true
  - name: ui-shell
    run: ../kigumi-plugins/ui-shell/bin/ui-shell
    config:
      title: Acme
```

- **`auth-basic`** signs people in with a password. `trustRoot: true` confirms that you trust it to say who people are. kigumi asks for that on every sign-in, permission and catalog plugin.
- **`ui-shell`** draws the top bar, the sidebar and the home page.

Add two people. The command asks for a password of at least 8 characters:

```sh
../kigumi-plugins/auth-basic/bin/auth-basic users add alice --data-dir data/auth-basic
../kigumi-plugins/auth-basic/bin/auth-basic users add bob --data-dir data/auth-basic
```

Start kigumi:

```sh
../kigumi/bin/kigumi run
```

Open http://127.0.0.1:8080 and sign in as alice. You see a home page with nothing on it yet.

> **It doesn't start?** The last line in the terminal says why. [Troubleshooting](troubleshooting.md#kigumi-doesnt-start) has the common ones.

## 2. Add a catalog

The catalog lists what your company runs and who owns it. You describe each thing in a YAML file. Save this as `my-portal/catalog/acme.yaml`:

```yaml
apiVersion: kigumi/v1
kind: Group
metadata:
  name: dev
  title: Developers
spec:
  type: team
---
apiVersion: kigumi/v1
kind: Group
metadata:
  name: admins
  title: Administrators
spec:
  type: team
---
apiVersion: kigumi/v1
kind: User
metadata:
  name: alice
spec:
  profile:
    displayName: Alice
  memberOf: [admins]
---
apiVersion: kigumi/v1
kind: User
metadata:
  name: bob
spec:
  profile:
    displayName: Bob
  memberOf: [dev]
---
apiVersion: kigumi/v1
kind: Component
metadata:
  name: shop
  title: Shop
  description: Where customers buy things.
spec:
  type: website
  lifecycle: production
  owner: dev
---
apiVersion: kigumi/v1
kind: Component
metadata:
  name: billing
  title: Billing
  description: Sends the invoices.
spec:
  type: service
  lifecycle: production
  owner: admins
```

Each block is an **entity**. Its `kind` says what sort of thing it is, and `owner` which group is responsible for it. The two `User` entities say which group alice and bob are in.

Add two plugins to the end of `kigumi.yml`:

```yaml
  - name: catalog
    run: ../kigumi-plugins/catalog/bin/catalog
    trustRoot: true
  - name: catalog-source-fs
    run: ../kigumi-plugins/catalog-source-fs/bin/catalog-source-fs
    config:
      path: ${PWD}/catalog
```

`catalog` shows the entities. `catalog-source-fs` reads them from your folder.

The catalog now has your people and groups, so let kigumi use them. Add this above `plugins:`:

```yaml
auth:
  users: catalog
```

Passwords stay with `auth-basic`. Names and groups come from the catalog, whichever way someone signs in.

kigumi reads its config when it starts, so stop it with Ctrl-C and start it again. **Catalog** is now in the sidebar, with Shop and Billing in it.

Now change the description of Shop in `acme.yaml`, save, and reload the page. Catalog files need no restart.

## 3. Decide who sees what

Until now, everyone who signs in can do everything. Sign in as bob in a private window, and you see Billing too.

Start from the sample policies:

```sh
cp -r ../kigumi-plugins/permission-rbac/examples/policies policies
```

Add the plugin to the end of `kigumi.yml`:

```yaml
  - name: permission-rbac
    run: ../kigumi-plugins/permission-rbac/bin/permission-rbac
    trustRoot: true
    config:
      sources:
        - files: {dir: policies}
```

Restart kigumi and compare:

- **alice** is in the `admins` group, and still sees everything. She also has a **Permissions** page with the rules in force.
- **bob** reads Shop, because his group owns it. Billing is marked **Limited**: he can find it and see who to ask, and nothing more.

The rules are in `policies/starter.yaml`. Edit them, and the change applies within seconds.

## What you have

```text
my-portal/
  kigumi.yml      which plugins run, and their settings
  catalog/        what your teams own
  policies/       who can do what
  data/           what plugins keep, such as passwords; back this up
```

Put everything but `data/` in git.

## Where to go next

Try these in your new portal:

| I want to | Read |
|---|---|
| Add a page of my own | [Build a plugin for your portal](plugins/tutorial.md), which continues from here |
| Read the catalog from git instead of a folder | [catalog-source-git](https://kigumi.sadman.xyz/kigumi-plugins) |
| Let people sign in with Keycloak, Entra ID, Google or another provider | [Sign-in](configuration/sign-in.md) |
| Let people start tasks from a form | The `workflows` plugin |
| Show docs next to each service | The `docs` plugin |
| Write better catalog files | [Catalog entities](catalog-entities.md) |

Each plugin's README in kigumi-plugins shows how to add it.

Before others depend on it:

1. [Check the config](cli.md) in CI with `kigumi validate`.
2. [Configure](configuration/server.md) the address people open, and HTTPS.
3. [Run it in containers](containers.md), if that is how you deploy.
4. [Watch and back it up](operations.md).
