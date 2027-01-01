# The kigumi command line

`kigumi` starts core. It is also how you check files, sign in, and work with a kigumi that is running.

```sh
kigumi auth login --server https://idp.example.com   # sign in once
kigumi status                                        # is it healthy, and who am I
kigumi plugin status catalog                        # one plugin in full
```

`kigumi help` lists every command, and `--help` after a command shows its flags. Commands that read take `--json`.

Some commands have other names, which do the same:

| Command | Also |
|---|---|
| `end-of-life` | `eol` |
| `event` | `ev`, `events` |
| `plugin` | `pl`, `plugins` |
| `scorecard` | `sc`, `scorecards` |
| `security` | `sec` |
| `workflow` | `wf`, `workflows` |

Use the full names in scripts, where others read them.

Flags can come before or after names: `kigumi plugin status catalog --json`. After `--`, nothing is a flag.

Commands exit 2 when you use them wrongly. They exit 1 when the answer is bad news, such as a plugin that isn't ready.

## Complete commands with Tab

kigumi completes commands, flags and values in bash, zsh, fish and PowerShell 7. Set it up once for your shell:

| Shell | Run |
|---|---|
| bash | `echo 'source <(kigumi completion bash)' >> ~/.bashrc` |
| zsh | `echo 'source <(kigumi completion zsh)' >> ~/.zshrc` |
| fish | `kigumi completion fish > ~/.config/fish/completions/kigumi.fish` |
| PowerShell | `Add-Content $PROFILE 'kigumi completion powershell \| Out-String \| Invoke-Expression'` |

Then open a new shell. An upgrade of kigumi needs no new setup: the script asks `kigumi` what fits each time. In zsh, the line has to come after the one that runs `compinit`. On macOS, use zsh, or a newer bash than the one it comes with: completion needs version 4.3.

- **Names of plugins, entities and workflows** come from the kigumi the command would call, so [sign in](#signing-the-command-line-in) first. You get those you may see.
- **When that kigumi doesn't answer** within 2 seconds, you still get commands, flags and fixed values.
- **`KIGUMI_API_TOKEN` stays here.** When you type `--server`, Tab uses only a token that `kigumi auth login` stored for that kigumi.

The files of a [release](https://github.com/kigumi-platform/kigumi/releases) have the scripts in `completions`, for packages.

## Color

On a terminal, kigumi colors what you look for first: states, errors and the names of columns. The words are the same without color, and files, pipes and `--json` never get it by themselves.

Every command has `--color`:

- **`auto`**, the default, is as above. It also uses no color when `NO_COLOR` is set or `TERM` is `dumb`.
- **`always`** uses color in a pipe too, such as `kigumi plugin status --color always | less -R`, or in the log of a CI job.
- **`never`** turns it off.

The colors are your terminal's own red, green and yellow, so they follow its theme.

## Without installing it

The `kigumi` container image is the command line too. Give it a command, and it runs that instead of starting kigumi:

```sh
docker run --rm -v "$PWD:/work" -w /work ghcr.io/kigumi-platform/kigumi:latest catalog validate catalog-info.yaml
```

For commands that call a kigumi, also give it the address and a token: `-e KIGUMI_SERVER=https://idp.example.com -e KIGUMI_API_TOKEN`. The image has no shell, so a CI system that runs its steps inside the image can't use it. Download the release file there.

## Which kigumi, and as whom

A command that calls a running kigumi finds its address in the first of these:

1. `--server <url>`
2. `KIGUMI_SERVER`
3. The kigumi you last signed in to with `kigumi auth login`

It sends the API token from the first of these:

1. `KIGUMI_API_TOKEN`
2. The file `KIGUMI_API_TOKEN_FILE` names, such as a mounted secret
3. The token `kigumi auth login` stored for that kigumi. A stored token is never sent to another one.

There are two exceptions:

- **`kigumi catalog validate` and `kigumi catalog schema`** work offline, and call a kigumi only with `--server`. So a check in CI doesn't change with the environment.
- **`kigumi plugin list` and `kigumi plugin health`** need no sign-in. With no `--server` or `KIGUMI_SERVER`, they use the address in the `--config` file. Next is the last login, then `http://127.0.0.1:8080`.

## Signing the command line in

```sh
kigumi auth login --server https://idp.example.com
```

You approve the request in your browser, where you sign in as usual. The command line then gets an API token of yours. It is an ordinary token, listed with your others in the web UI, where you can end it.

This needs a plugin that provides `cli-login.v1`, usually auth-token. Without one, make a token in the web UI and set it as `KIGUMI_API_TOKEN`.

### Without a browser

`--device` shows a code to enter at an address you open on any device. This happens by itself over SSH, and on Linux or BSD without a display (except in WSL).

### What the token can do

By default, the token can only read (`*:read`). Ask for more like this:

| Flag | The token can |
|---|---|
| `--scope catalog:write` | Change things through one plugin. You can repeat `--scope`. |
| `--scope core:read` | Read core's own API. |
| `--full-access` | Do everything you can, in every plugin. |
| `--days 30` | Last this long. The server refuses more than it allows, and the command prints why. |

A scope is `<plugin>:read` or `<plugin>:write`. `core` stands for core's own API, and `*` for every plugin.

On the approval page you can give less than was asked, never more: fewer scopes, a list of permissions or a shorter life. The command prints what you approved.

### See and end a login

```sh
kigumi auth status    # the token's name, scopes, permissions and end, and who it acts as
kigumi auth logout    # end the token and forget it
```

- `auth status` exits 1 when the token no longer works.
- If the server can't end the token, `auth logout` keeps the login. `--local` forgets it on this machine only, and the token keeps working until it ends.
- Commands warn you when a stored token ends within 7 days. They never send one that has ended.

### Where the token is kept

In `credentials.json`, in the first of these folders:

- `KIGUMI_CONFIG_DIR`
- `~/.config/kigumi` on Linux
- `~/Library/Application Support/kigumi` on macOS
- `%AppData%\kigumi` on Windows

Only you can read it: the folder has mode `0700` and the file `0600`. As ssh does with a private key, kigumi refuses a file that others can read or write, and tells you how to fix it.

Tokens are sent only over `https`. Plain `http` works only to this machine (`localhost`, `127.0.0.0/8` or `::1`).

## In a CI job

A CI job can get a short-lived token for a service account, so you don't store a secret. In GitHub Actions, give the job `permissions: id-token: write` and run:

```sh
kigumi auth exchange --server https://idp.example.com \
  --service-account serviceaccount:default/deploy-bot \
  --github-actions --audience https://idp.example.com --github-env
```

The job's platform signs a token, and kigumi exchanges it for one of the service account. Two things must be set up:

- a plugin that provides `token-exchange.v1`, usually auth-token, which accepts your CI platform;
- a rule in the account's `spec.federation` that accepts the job's token.

| Flag | What it does |
|---|---|
| `--github-actions --audience AUD` | Takes the job's token from GitHub Actions. |
| `--token-env NAME` | Takes it from a variable, such as GitLab's `id_tokens`. |
| `--token-file FILE` | Takes it from a file. |
| `--github-env` | Sets `KIGUMI_API_TOKEN` and `KIGUMI_SERVER` for the job's later steps, and masks the token in the log. |
| `--lifetime`, `--scope`, `--permission` | Ask for less than the rule allows. |
| `--json` | Prints the whole answer. |

Without `--github-env` or `--json`, it prints only the token, for `export KIGUMI_API_TOKEN=$(...)`.

- It stores nothing.
- It sends tokens only over `https`, or to this machine. That includes the request for GitHub's token.
- It refuses a token that isn't plain printable text without spaces. So a faulty server can't set other variables for the later steps.

## Run and check kigumi

| Command | What it does |
|---|---|
| `kigumi run` | Starts core and every plugin. `--log-level debug` logs more for this run. |
| `kigumi validate` | [Checks the config](configuration.md#checking-a-config), plugins' options and what they need, without starting anything. |
| `kigumi schema` | Prints the JSON Schema of `kigumi.yml`, for [your editor](configuration.md#completion-in-your-editor) and CI. |
| `kigumi config show` | Prints the config [core runs with](configuration/environment.md#see-the-result), without secrets. |
| `kigumi version` | Prints this command line's version. |

The first four take `-c <file>`. The default is `kigumi.yml`.

## Plugins' records

These read `kigumi.yml` and run on core's machine. Name plugins to leave out the others.

| Command | What it does |
|---|---|
| `kigumi db status` | Shows where the records of core (`kigumi`) and each plugin are, and the version of the schema. |
| `kigumi db setup` | Makes each [schema and login](configuration/database.md#make-the-schemas-and-logins) in PostgreSQL. `--dry-run` only shows what it would make. |
| `kigumi db migrate` | Brings schemas up to date, for [`database.migrate: manual`](configuration/database.md#change-schemas-yourself). |
| `kigumi db check` | Reads every record and compares the schemas. It exits with 1 when something is wrong or waits. |
| `kigumi db export -o <file>` | Writes the records to one file, for a [backup or a move](configuration/database.md#export-and-import). kigumi can be running. |
| `kigumi db import <file>` | Reads such a file in. Stop kigumi first. |
| `kigumi db copy` | Copies the SQLite files [to PostgreSQL](configuration/database.md#move-to-postgresql), or back with `--to sqlite`. Stop kigumi first. |

Run them as the user kigumi runs as. For a plugin in its own container, run its program there: `<plugin> db status`.

## Run a plugin's own command

Some plugins have commands of their own, such as adding a user:

```sh
kigumi plugin exec auth-basic users add alice
```

It runs the plugin's program with the data directory and database that `kigumi.yml` gives the plugin. kigumi can be running or not. Everything after the plugin's name goes to the program, `-h` too.

For a plugin in its own container, run its program there: `auth-basic users add alice`.

## Write a plugin

| Command | What it does |
|---|---|
| `kigumi plugin new NAME` | Writes a small working plugin in Go into a new folder: a page, its manifest and a test. |
| `kigumi dev` | Starts kigumi like `kigumi run`, and builds and restarts a plugin [each time you save it](plugins/running.md#change-and-restart). |

- **`kigumi plugin new`** never writes into a folder that has files. `--dir` names another folder, and `--module` another Go module than `example.com/NAME`.
- **`kigumi dev`** watches every plugin whose source it finds. Name plugins to watch only those. It only listens on your computer.

## Look at a running kigumi

| Command | What it does | Needs |
|---|---|---|
| `kigumi status` | Is it healthy, how many plugins and [replicas](operations/monitoring.md#replicas) are ready, and who you are. | Nothing |
| `kigumi plugin list` | The plugins, with their status. | Nothing |
| `kigumi plugin health` | The same for probes. Exits 1 while kigumi can't take traffic: sign-in, permissions or the catalog is down. | Nothing |
| `kigumi plugin status` | Every plugin in detail. With a name, that one in full: replicas, conditions, restarts and circuit breaker. | `core.status.read` |
| `kigumi reload` | Applies a [changed kigumi.yml](configuration.md#applying-a-change). Exits 1 if the file has a problem, a changed plugin can't run or a [replica](configuration.md#with-several-replicas) didn't reload. | `core.config.reload` |
| `kigumi plugin restart PLUGIN` | Restarts a plugin core runs, and waits until it is ready. | `core.plugins.restart` |
| `kigumi event watch` | Events for you, as they happen. `--all` shows every event with its data. | `core.events.watch` for `--all` |
| `kigumi event types` | The event types plugins publish, and who subscribes. | A sign-in |

- **`kigumi status`** exits 1 when kigumi isn't healthy. With no kigumi to call, it prints its own version and how to name one.
- **`kigumi plugin status`** exits 1 when a plugin isn't ready. [Health](plugins/health.md) explains what it shows.
- **`kigumi plugin restart`** starts the program as it is on disk now, so it also loads a [plugin you just rebuilt](plugins/running.md#change-and-restart). Waiting needs `core.status.read` too. `--wait=false` doesn't wait.
- **With several [replicas](configuration.md#with-several-replicas) of core,** each restarts the plugin in turn, starting with those where it isn't ready. `--not-ready` restarts it only on those. The command lists how each one did and exits 1 when one failed. It always waits then, for up to a minute per replica.
- **`kigumi event watch`** connects again by itself, and tells you if it missed events. See [Events](plugins/events.md).

## Work with the catalog

Check catalog files before you merge them:

```sh
kigumi catalog validate catalog-info.yaml                                   # offline
kigumi catalog validate --server https://idp.example.com catalog-info.yaml  # against the live catalog
```

Offline, it reads the files as the catalog does and checks them against the [entity contract](catalog-entities.md).

| Flag | What it does |
|---|---|
| `--catalog DIR` | Also checks names and references against the rest of your catalog files. |
| `--extra-kind-schemas DIR` | Adds kinds that aren't built in, such as permission-rbac's. |
| `--strict` | Fails on warnings too. |
| `--server URL` | Asks a running kigumi instead. It checks names, references across every source, and the rules of the plugins that own a kind. A read-only token is enough. |
| `--new` | With `--server`: a name that is already taken is an error. |

For completion and errors in your editor, save the entity contract as a JSON Schema:

```sh
kigumi catalog schema > catalog.schema.json
```

`--kind Component` gives one kind's. `--extra-kind-schemas` works here too.

### What a change touches

```sh
kigumi catalog affected --base origin/main
```

This lists the entities a change to a repository touches, and who owns them. CI can use it to build, test or ask for reviews only where something changed.

It goes by the folders in the entities' `spec.repositories`. The deepest folder with the file wins, as in CODEOWNERS.

| Flag | What it does |
|---|---|
| `--base REF`, `--path FILE`, `--paths-from FILE`, `--all` | What changed: since a git ref, a file, a list of files, or everything. Give one of them. |
| `--repository URL` | The repository. By default, the one the git remote points to. |
| `--names`, `--folders` | Print one per line, for scripts. |
| `--fail-on-unowned` | Exits 3 when a changed file is in no entity's folder. |

## Work with workflows

| Command | What it does |
|---|---|
| `kigumi workflow waiting` | Lists a workflow's runs that wait for approval. |
| `kigumi workflow run approve`, `kigumi workflow run reject` | Decides on such a run. |
| `kigumi workflow triggers` | Shows what a workflow's triggers did with changes and events, and pull requests from forks that wait for approval. |
| `kigumi workflow approve`, `kigumi workflow refuse` | Decides on such a pull request. |
| `kigumi workflow gate` | Asks, from a run's first step, whether the run may go on. `--secrets-file` also tells it where its secrets are. |

`--help` shows what each needs.

## Look at scorecards

```sh
kigumi scorecard show checkout        # its level on each scorecard, and what to fix next
kigumi scorecard explain checkout     # why its checks fail
```

`checkout` is short for `component:default/checkout`. You need the scorecards plugin, and see the scorecards and entities you can read.

| Flag | What it does |
|---|---|
| `--scorecard NAME` | Only this scorecard. A name, `namespace/name` or a full ref. |
| `--check ID` | With `explain`: only this check, also when it passes. |
| `--all` | With `explain`: the checks that pass too. |
| `--json` | Prints the results as the [API](../spec/capabilities/scorecard.v1/openapi.yml) answers them. |

## See what is out of support

```sh
kigumi end-of-life show checkout                  # until when its software is supported, and what to move to
kigumi end-of-life list --state ended             # everything that is out of support, by software
kigumi end-of-life list --entities --owner shop   # how the services of one team stand
```

You need the end-of-life plugin at its usual address, `/end-of-life`. You see the entities you can read.

| Flag | What it does |
|---|---|
| `--entities` | With `list`: one row for each entity, not for each version. |
| `--owner REF` | Only what a group or user owns. `shop` is short for `group:default/shop`. |
| `--within REF` | Only what is inside a system, a domain or another entity. |
| `--environment REF` | Only what runs there. |
| `--state STATE` | `ended`, `endingSoon`, `securityOnly`, `supported`, `noEndAnnounced` or `unknown`. |
| `--software NAME` | Only this software, by its short name such as `php`. |
| `--json` | Prints the plugin's own answer, for scripts. |

## See what to fix first

```sh
kigumi security show checkout                      # its security problems, the most urgent first
kigumi security list --owner shop --state fixNow   # the services of a team with something to fix now
kigumi security list --problems --level fixSoon    # each problem, and how many entities have it
kigumi security problem CVE-2021-44228             # who has it, who is free of it, and who wasn't scanned
```

You need the security plugin at its usual address, `/security`. You see the entities you can read. Which problems they have takes the permission `security.finding.read`.

| Flag | What it does |
|---|---|
| `--all` | With `show`: lists the problems that can wait too. |
| `--problems` | With `list`: one row for each problem, not for each entity. |
| `--owner REF` | Only what a group or user owns. `shop` is short for `group:default/shop`. |
| `--within REF` | Only what is inside a system, a domain or another entity. |
| `--environment REF` | Only what runs there. |
| `--state STATE` | With `list`: `fixNow`, `fixSoon`, `plan`, `later`, `notScanned` or `clean`. |
| `--level LEVEL` | With `list --problems`: `fixNow`, `fixSoon`, `plan` or `later`. |
| `--late` | With `list`: only what is past its due date. |
| `--among AMONG` | With `problem`: lists `affected` (the default), `accepted`, `free` or `notScanned` entities. |
| `--json` | Prints the plugin's own answer, for scripts. |

## Work with the audit trail

| Command | What it does | Needs |
|---|---|---|
| `kigumi audit verify` | Checks that no event was changed, removed or moved, and that a key you trust signed the log. Exits 1 if not. | The log's files |
| `kigumi audit query` | Shows the newest events. | See below |
| `kigumi audit tail` | Shows events as they are stored. | See below |
| `kigumi audit export` | Writes events as JSON lines, CSV or OCSF. | See below |
| `kigumi audit export --bundle` | Writes a signed bundle for auditors, which `kigumi audit verify` checks. | `audit.export.create` |
| `kigumi audit hold list` | Lists [legal holds](operations/audit.md). | `core.audit.hold.read` |
| `kigumi audit hold create`, `kigumi audit hold release` | Places or releases one. | `core.audit.hold.manage` |
| `kigumi audit restriction list`, `kigumi audit restriction create`, `kigumi audit restriction lift` | [Restricts](operations/privacy.md) a person's events (GDPR Art. 18). | `audit.restriction.manage` |

`query`, `tail` and `export` read from the [audit plugin](https://kigumi.sadman.xyz/kigumi-plugins).

- **What you see:** every event with `audit.event.read`. Without it, only what you did yourself.
- **What you can export:** what you did yourself (`--mine`), which anyone can. For more, you need `audit.export.create`.
- **Filters:** `--type`, `--actor`, `--group`, `--outcome`, `--severity`, `--resource`, `--entity`, `--trace`, `--since` and more.
- **A bundle** needs a time span and a file: `--from`, `--to` and `-o`.

A legal hold keeps the events of an actor, resource, type, action or time span. A restricted person shows under a pseudonym on the Audit page, in searches and in exports. Nothing is deleted.

Exports, holds and restrictions are themselves recorded in the trail.
