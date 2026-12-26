# Database options

Plugins keep records, such as API tokens and inboxes. By default each has a SQLite file in its [data directory](server.md), and there is nothing to set up. Use PostgreSQL to have all records in one database, with your usual backups, or to run several copies of a plugin:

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
| `database.keyFile` | | A file with the [key](#the-key) that plugins' passwords come from. |
| `database.adminUrlFile` | none | A file with the URL of a user that [makes schemas and logins](#make-the-schemas-and-logins). |
| `database.rolePrefix` | `kigumi_` | Starts the name of each schema and role. Change it when several kigumis share a server. |
| `database.migrate` | `auto` | When plugins [change their schemas](#change-schemas-yourself): `auto` or `manual`. |
| `database.maxConnections` | `10` | The most connections each copy of a plugin opens. |

Core keeps nothing in the database. Its [audit trail](audit.md) stays in files, so it can record and be checked while the database is down.

## Who can read what

Each plugin has a schema and a login of its own, and can't read another plugin's records.

The connection to another machine is encrypted, and the server's certificate is checked. For a private CA, add `?sslrootcert=/path/ca.pem` to the URL. `sslmode` changes the check, as in every PostgreSQL client. Keep `verify-full` in production.

## The key

Core derives each plugin's password from the key, so you store one secret instead of one per plugin. Make it once:

```sh
openssl rand -base64 48 > database.key
```

Whoever has the key can read every plugin's records. Give it to core only. Every replica of core needs the same one.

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

A new version of a plugin can need a change to its schema. With `auto` it makes the change as it starts. If several copies start at once, one does it and the others wait.

With `manual` the plugin waits, answers `503` and says so on the Status page. Look first, then make the change:

```sh
kigumi db status
kigumi db migrate
```

The version before keeps working on the new schema, unless the plugin's release notes say otherwise. To go back past such a change, restore a backup.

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

The SQLite files stay as they were. Delete them once you are happy with the move, as they hold password hashes too. To go back instead, run `kigumi db copy --to sqlite --replace` with kigumi stopped, then remove the `database` setting.

Keys in files, such as `token.key` of auth-token, stay in the data directory. The records need them, so keep both.

## Export and import

An export is one file with the records of every plugin, or of those you name:

```sh
kigumi db export -o records.zip
```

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

Plugins that need it answer `503`, and go on by themselves once it is back. Meanwhile:

- Nobody can sign in, and API tokens are refused.
- People who are signed in can go on for about two minutes. Then their requests are refused until the database is back. Nobody has to sign in again.
- Plugins that keep no records work as before.
