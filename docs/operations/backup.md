# Backup and restore

## Back up

Copy the whole data directory (`server.dataDir`) while core runs. It holds core's files and those of each plugin core runs. If `audit.dir` is elsewhere, copy it at the same time.

You don't need to stop core. It only adds to the audit log, and writes every other file to a temporary one first. At worst, the copy's last event is cut short, and the next start drops it.

Plugins' records are in the data directory only while they use SQLite, and a plain copy of a SQLite file in use can miss the latest changes. Take them with [`kigumi db export`](../configuration/database.md#export-and-import), or back up the PostgreSQL database.

Then check the copy:

```sh
kigumi audit verify --key audit-key.pub <backup>/audit/<instance>
```

What each plugin keeps, and whether to back it up, is in the plugins' [backup guide](https://kigumi.sadman.xyz/kigumi-plugins). It also lists plugins whose files need more than a copy, and keys to keep apart.

## Core's files

In `audit.dir` (`<dataDir>/audit` by default):

| File | Holds | Back up | If lost |
|---|---|---|---|
| `<instance>/*.jsonl` | The audit log | Yes, or rely on your [sinks](audit-sinks.md) | Its events are only in the sinks and backups. See [Restore](#restore) |
| `<instance>/sinks/<plugin>.json` | How far each sink is | With the log | Each sink gets the whole log again, and treats it as duplicates |
| `checkpoint.key` | The key that signs the log, unless you set `audit.signingKeyFile` | Apart from the log, as a secret | Core makes a new one. Old checkpoints still verify with the public keys |
| `keys/*.pem` | Every public key the log was signed with | Yes, and give a copy to whoever checks the log | Old checkpoints can't be checked without your own copy |
| `holds.json` | Legal holds, placed and released | Yes | Retention may delete what they kept. Place them again at once |
| `config-state.json` | The settings core last loaded | With the log | The next load records every setting, as at a first start |

It is better to mount the signing key from your secret store with `audit.signingKeyFile` than to back up `checkpoint.key`.

When core keeps sessions, it has one more file, `<dataDir>/kigumi/sessions.json`. With a [`database`](../configuration/database.md) it is there instead. It holds the sessions, and what core knows of each user, such as when they were last active and their time zone. Back it up with the rest. If it is lost:

- everyone signs in again
- API tokens wait until their owners sign in
- people choose their time zone again

Rate limits and events live in memory only.

## Restore

**Never let core continue an older log under the same name.** It would give new events numbers that the sinks already have for other events.

1. Stop core.
2. Put the directory back. Folders need mode `0700`, files `0600`.
3. If the log lost events that the sinks have, choose a new `audit.instance`, such as `kigumi-1-r1`. This is likely after any loss. Core then starts a new chain.
4. Start core and run `kigumi status`. Core's conditions show whether the log records, the sinks take it and checkpoints sign it.
5. Note why in your incident ticket. The old chain ends at its last event in the sinks, and the new one begins at its first.

The old chain stays whole in the sinks and the backup. `kigumi audit verify` checks each chain on its own.

### If you restored under the old name

The audit plugin notices. Its condition `ChainIntact` becomes `False`, with "a different event with this seq was received before", and [KigumiAuditChainBroken](alerts.md#kigumiauditchainbroken) fires.

1. Stop core.
2. Keep the old instance's folder as evidence. The events written since the restore are there.
3. Set a new `audit.instance`.
4. Start core.
