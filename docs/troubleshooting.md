# Troubleshooting

Find what you see, and what to do about it.

- [kigumi doesn't start](#kigumi-doesnt-start)
- [Someone can't sign in](#someone-cant-sign-in)
- [Something is missing or forbidden](#something-is-missing-or-forbidden)
- [A page doesn't work](#a-page-doesnt-work)
- [Get more information](#get-more-information)

## kigumi doesn't start

The last line it prints starts with `error:`. To find most mistakes without starting anything, run `kigumi validate`.

| The error | What to do |
|---|---|
| `at least one plugin is required` | List your plugins under `plugins:` in `kigumi.yml`. |
| `no auth plugin configured` | Add a sign-in plugin, such as `auth-basic`. |
| `Set trustRoot: true on it to confirm` | The plugin decides who people are or what they can do. If you trust it, add [`trustRoot: true`](operations/trusting-plugins.md). |
| `unknown key` | A typo, or a key in the wrong place. The error has the line. |
| `environment variable NAME is not set` | The file uses `${NAME}`. Set it before you start kigumi. |
| `requires "catalog.v1" but no plugin provides it` | Add a plugin that provides the capability. For `catalog.v1` that is `catalog`, and for `workflow.v1` an engine such as `workflow-dagu`. |
| `additional properties 'titel' not allowed` | The plugin has no such setting. Its README lists them. |
| `no such file or directory`, after `start plugin` | The path in `run:` is wrong, or the plugin isn't built. A relative path starts at the folder of `kigumi.yml`. |
| `address already in use` | Another program uses the port. Often that is a kigumi you started before. Stop it, or change `server.listen`. |

## Someone can't sign in

**The page asks to sign in again and again.** With `auth.users: catalog`, a person needs a `User` entity. Without one, they count as not signed in. Add it, or [let them in anyway](configuration/sign-in.md#people-the-catalog-doesnt-have).

**The right password is refused.** After too many failed attempts, `auth-basic` locks the user name for a minute, or the address for 15. Wait, or restart the plugin.

**They have the wrong groups.** Look at what kigumi knows about them. Open `/_kigumi/me` in their browser:

- With `auth.users: auth`, groups come from the sign-in plugin.
- With `auth.users: catalog`, they come from `memberOf` on the `User` entity, and the sign-in plugin's groups are ignored.

[Sign-in](configuration/sign-in.md) has the details.

## Something is missing or forbidden

**An entity isn't in the catalog.** Work through these:

1. Look at the catalog's **Problems** page, as an administrator. A mistake in the file is listed there.
2. Check that a source reads the file: its path, and its `include` patterns.
3. Sign in as an administrator. If it shows for them, it is a matter of permissions.

**An entity is marked Limited.** The person can find it, but not read it. Policies decide that.

**A page or action is forbidden, or not in the menu.** Open **Permissions** as an administrator. It shows the roles, bindings and rules in force, and problems in your policy files. A deny rule wins over every allow.

**A new policy does nothing.** Give it about ten seconds. If it has a mistake, the last good set stays in force and the Permissions page shows the problem.

**A list of "my" things is empty.** "My groups" are those on the person's `User` entity. Check `memberOf` there.

## A page doesn't work

**"… is not available right now".** The plugin isn't ready. Its status names the cause:

```sh
kigumi plugins status catalog
```

[Failures and recovery](operations/failures.md) explains each status, and what heals by itself.

**A change to `kigumi.yml` does nothing.** kigumi reads it when it starts. Restart it.

**A plugin you rebuilt still acts like the old one.** Restart it with `kigumi plugins restart NAME`, or use [`kigumi dev`](plugins/running.md#change-and-restart), which does it for you. If `kigumi dev` lists the plugin as not watched, tell it [where the source is](plugins/running.md#where-the-source-is).

## Get more information

- **The Status page,** in the user menu, shows every plugin and how it is doing.
- **The log** goes to the terminal. For more of it, set [`telemetry.log.level`](configuration/telemetry.md) to `debug`, for all of kigumi or for one plugin.
- **A failed request** has an `X-Request-Id` in its answer. Search the log for it to find every line about that request.
- **The config in force,** and where each value came from: `kigumi config show --origin`.

Still stuck? Open an issue with the error, the output of `kigumi version`, and the part of `kigumi.yml` it is about. Leave out passwords and tokens.
