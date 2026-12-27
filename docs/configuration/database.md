# Database options

Plugins keep records, such as API tokens and inboxes. Core keeps who is signed in. By default these are files in the [data directory](server.md), SQLite for plugins, and there is nothing to set up. Use PostgreSQL to have everything in one database, with your usual backups, or to run [several replicas](../operations/high-availability.md):

```yaml
database:
  url: postgres://db.example.com:5432/kigumi
  keyFile: /run/secrets/database.key
  adminUrlFile: /run/secrets/database-admin-url
  rolePrefix: kigumi_
  migrate: auto
  maxConnections: 10
```

You need PostgreSQL 15 or later, and an empty database.

| Key | Default | Meaning |
|---|---|---|
| `database.url` | | The server and database, with no user or password. |
| `database.keyFile` | | A file with the [key](#the-key) that the passwords of core and its plugins come from. |
| `database.adminUrlFile` | none | A file with the URL of a user that [makes schemas and logins](#make-the-schemas-and-logins). |
| `database.rolePrefix` | `kigumi_` | Starts the name of each schema and role. Change it when several kigumis share a server. |
| `database.migrate` | `auto` | When core and plugins [change their schemas](#change-schemas-yourself): `auto` or `manual`. |
| `database.maxConnections` | `10` | The most connections core opens, and each replica of a plugin. Core opens one more to hear of changes. |

Core keeps these in the database:

- sessions, and sign-ins in progress. A browser's cookie isn't there, only its hash.
- what it knows of each person: their groups when they last signed in, and the time zone and theme they chose.
- how much each caller has left of its [rate limit](server.md#rate-limits).
- the latest [events](server.md#events), so that every replica hands out the same ones.
- reloads and plugin restarts on their way to the other [replicas](../configuration.md#with-several-replicas), with who asked. They go after a day.
- which replicas of core run, [what they report](../operations/monitoring.md#replicas), and the public keys they sign with. Private keys stay in memory.
- the [legal holds](../operations/audit.md#legal-holds). The audit log itself stays in files, one log for each replica.

Its [audit trail](audit.md) stays in files, so it can record and be checked while the database is down.

## Who can read what

Core and each plugin have a schema and a login of their own, and no plugin can read another's records or core's.

The connection to another machine is encrypted, and the server's certificate is checked. For a private CA, add `?sslrootcert=/path/ca.pem` to the URL. `sslmode` changes the check, as in every PostgreSQL client. Keep `verify-full` in production. The user that makes schemas connects the same way, unless its own URL has an `sslmode`.

## The key

Core derives each password from the key, so you store one secret instead of one per plugin. Make it once:

```sh
openssl rand -base64 48 > database.key
```

Whoever has the key can read every record. Give it to core only. Every replica of core needs the same one.

### Change the key

Each key has its own logins, so nothing stops meanwhile:

1. Replace the file, and run `kigumi db setup` unless core does it for you.
2. Restart core. Its plugins sign in with the new key.
3. Run `kigumi db setup --remove-old-logins`. The old key is now useless.

## Make the schemas and logins

A database user makes them. It needs `CREATEROLE`, and `CREATE` on the database:

```sql
CREATE ROLE kigumi_admin LOGIN CREATEROLE PASSWORD '...';
GRANT CREATE ON DATABASE kigumi TO kigumi_admin;
```

Then choose who uses it:

- **Core,** with `database.adminUrlFile`. A plugin you add gets its place as it starts.
- **You,** with `kigumi db setup`, so core never has this login. Run it again when you add a plugin.

```sh
KIGUMI_DATABASE_ADMIN_URL=postgres://kigumi_admin:...@db.example.com:5432/kigumi kigumi db setup
```

It makes only what is missing, so you can run it any time.

## Change schemas yourself

A new version of core or a plugin can need a change to its schema. With `auto` it makes the change as it starts. If several replicas start at once, one does it and the others wait.

With `manual` it waits, answers `503` and says so on the Status page. Look first, then make the change:

```sh
kigumi db status
kigumi db migrate
```

The version before keeps working on the new schema, unless the release notes say otherwise. To go back past such a change, restore a backup.

## Move to PostgreSQL

1. Stop kigumi.
2. Add the `database` setting to `kigumi.yml`.
3. Make the schemas, copy the records, and check them:

    ```sh
    kigumi db setup
    kigumi db copy
    kigumi db check
    ```

4. Start kigumi.

The copy reads back what it wrote and compares it. Each plugin's records are copied whole or not at all. If a plugin fails, fix the cause and run `kigumi db copy <plugin>` for that one.

People stay signed in: the copy brings the sessions along. If you skip it, core reads its own file, `sessions.json`, in at the first start and renames it to `sessions.json.imported`. Plugins start with no records.

The SQLite files stay as they were. Delete them once you are happy with the move, as they hold password hashes too. To go back instead, run `kigumi db copy --to sqlite --replace` with kigumi stopped, then remove the `database` setting.

Keys in files, such as `token.key` of auth-token, stay in the data directory. The records need them, so keep both.

## Export and import

An export is one file with the records of core and every plugin, or of those you name. Core is `kigumi`:

```sh
kigumi db export -o records.zip
```

Of core it has what people chose, such as their time zone, and not their sessions: after an import, people sign in again.

You can export from SQLite and import to PostgreSQL, or the other way round. A newer version of a plugin can import what an older one exported.

To put the records back, stop kigumi and run:

```sh
kigumi db import records.zip
```

The import checks the whole file before it changes anything. It refuses a plugin that has records already. Add `--replace` to delete those first.

**Keep the file as you keep secrets.** It holds password hashes, sign-ins and the keys that sessions are signed with. Only its owner can read it, but it is not encrypted.

For a plugin that runs elsewhere, use its own program there: `<plugin> db export > records.jsonl` and `<plugin> db import < records.jsonl`.

The [audit log](../operations/audit.md) records each export, import, copy, setup and migration, with the operating system user who ran it. If kigumi is stopped, it records them when it starts.

## Another server for one plugin

Give the plugin a URL of its own, user and password included:

```yaml
plugins:
  - name: auth-token
    run: ./kigumi-plugins/auth-token/bin/auth-token
    database:
      urlFile: /run/secrets/auth-token-database-url
      maxConnections: 5
```

You make the user and its schema. The user's `search_path` must name the schema.

A plugin that runs elsewhere takes the same from its own environment, as `KIGUMI_DATABASE_URL_FILE`. With `KIGUMI_DATABASE=core` it uses the database of `kigumi.yml`.

## When the database is down

Core and plugins that need it answer `503`, and go on by themselves once it is back. Meanwhile:

- Nobody can sign in or out, and API tokens are refused.
- People who were active just before can go on: for about two minutes when their auth plugin needs the database too, else for five. Then their requests are refused until the database is back. Nobody has to sign in again.
- A core that starts without its database takes no traffic: `/_kigumi/health` answers `503` until it is there.
- Plugins that keep no records work as before.
