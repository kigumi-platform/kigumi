# Audit log

Core records who did what as audit events: one JSON object per line, in files on its disk. An action waits until its event is on disk, so nothing that must be recorded happens unrecorded.

The audit log is on by default. For production:

```yaml
audit:
  dir: /var/lib/kigumi/audit                        # a volume of its own
  signingKeyFile: /run/secrets/kigumi-audit-key.pem # not on the same disk as the log
  maxSize: 50GB                                     # less than the volume
  retentionDays: 400
  sinks:
    - plugin: audit-sink-s3                         # a copy away from the host
```

[Audit sinks](audit-sinks.md) sets up the copy, and [Configuration](../configuration.md) lists every setting. [Audit events](../audit-events.md) lists every kind of event and its fields.

## Check it

```sh
kigumi audit verify -c kigumi.yml                               # the log of this config, with the keys beside it
kigumi audit verify --key audit-key.pub /var/lib/kigumi/audit   # with your own copy of the public key
```

It exits 1 when an event was changed, removed or reordered, or a checkpoint isn't signed by a key you trust.

Each event holds the hash of the one before it. A checkpoint then signs the chain with core's Ed25519 key. Core signs as it starts and stops, after every `audit.checkpoint.every` events, and after `audit.checkpoint.interval`.

### Protect the key

By default, core makes a key in `audit.dir` and keeps its public key under `keys/`. Whoever can write the log can then also sign it again. In production:

1. Mount the key from a secret, with `audit.signingKeyFile`.
2. Give a copy of its public key to whoever checks the log.
3. Keep the old public keys when you change the key. Old checkpoints need them.

## What core records

- **Sign-ins and sessions:** each sign-in, and whether the user proved again who they are. Also each sign-out, and each session that someone ended or that ended by itself.
- **Actions:** each operation core audits, such as restarting a plugin or starting a workflow run. The event shows whether it succeeded, failed or was denied, who did it, through which plugin, and the request's id and trace.
- **Permission checks:** every denial, and the grants you name in `audit.sensitivePermissions`.
- **Refused plugins:** a plugin that calls a capability it doesn't declare, or one only core may call.
- **Configuration:** each load of `kigumi.yml`.

Contracts mark the actions core audits with `x-kigumi-audit` and `emitter: core`.

A session ends by itself when it is idle or past its lifetime. The oldest also ends when a user has more than `auth.sessions.maxPerUser`.

`audit.sourceIp` sets how much of a caller's address is kept: all of it (`full`), only its network (`truncated`) or nothing (`off`).

### Repeated checks

Pages ask for the same permissions on every load, so core records the same decision once in 5 minutes. The same means the same person, permission, resource, answer and reason. For a refused plugin, it means the same plugin, capability and reason.

Checks asked together, as when a list is filtered to what someone may see, become one event for each permission and answer. It has the number of checks in `data.checks`, and no resource.

### Changes to kigumi.yml

Each start and reload writes a `core.config.load` event with the file's hash. It lists the settings and plugins that changed since the last load, and the plugins core trusts to authenticate people and decide permissions.

- **Security settings** come with their values before and after. The first load records all of them. You can therefore see that someone lowered `audit.retentionDays`, or set `audit.onFailure` to `continue`.
- **Which settings:** the `audit`, `auth` and `permissions` controls, `server.trustedProxies` and `server.contractCheck`. [Audit events](../audit-events.md) lists them.
- **Plugins' settings** are only named, because they may hold secrets.
- **Who changed the file** is in your git history.

## Where it is

The log is in `audit.dir`, by default `<dataDir>/audit`. Each instance has a folder of its own, named by `audit.instance` (the host name by default). Each file is named by the number of its first event. Put the folder on a volume of its own.

## When the log cannot write

The disk may be full, for example. `audit.onFailure` decides what happens:

- **`refuse`,** the default: an action that must be recorded gets `503 audit_unavailable`. `kigumi_audit_actions_refused_total` counts these.
- **`continue`:** the action goes on without a record. `kigumi_audit_refused_total` counts these.

Core tries again every second, and goes on once a write succeeds.

**Ending access always works.** Signing out, and ending or revoking sessions, go ahead, so that a full disk keeps nobody signed in. Their events are lost, but core logs and counts them as failed writes.

**After a crash,** the last file may end in part of an event. That event was never confirmed, so core drops it at the next start and logs a warning.

## How long it is kept

By default, core keeps everything. Set `audit.maxSize` below the size of the volume, so that the log stops before the disk is full. Set `audit.retentionDays` so that old files go.

With `audit.retentionDays: 400`, core deletes a file once all of these are true:

- its events are older than 400 days
- every sink has taken them, so that a copy exists elsewhere
- a checkpoint signs them
- no [legal hold](#legal-holds) covers them

Core looks every 10 minutes. It deletes from the oldest file on, and never the one it is writing to.

**Deletion leaves a record.** Core first writes a `core.audit.prune` event with the numbers of the events that go, and the last one's hash. `kigumi audit verify` then accepts that the log starts late. Without that event, it fails: someone removed the start.

**How many days?** Ask your auditors and your lawyers. A year is common for SOC 2 evidence. Keep the copy in your sinks as long as you must, with their own retention, such as S3 Object Lock.

## Legal holds

A legal hold keeps events whatever the retention, for example during a lawsuit or an investigation.

```sh
kigumi audit hold create --reason "Matter 114: contract dispute" --actor user:default/bob --from 2026-06-01 --review-by 2027-06-30
kigumi audit hold list                                           # --all with the released
kigumi audit hold release hold-3f2a91c0e1d2b4a5 --reason "Settled"
```

A hold can cover one person's events, those on an entity or on what it owned, a type, one action, or a time span. With none of these, it covers every event.

- **Who may:** `core.audit.hold.manage` places and releases holds, on the Audit page or with the CLI and a `core:write` token. `core.audit.hold.read` only shows them. Nobody has either by default. Grant them to legal or compliance.
- **Not in `kigumi.yml`:** holds go through core's API. They take effect at once, record who placed them and why, and keep a case's name out of git.
- **Recorded:** placing and releasing a hold are events too, with the reason. Core refuses both when it can't record them.
- **Never deleted:** a released hold stays on record, in `<audit.dir>/holds.json`. A backup of the folder includes it.
- **For every replica:** with a [database](../configuration/database.md), the holds are kept there and apply to the log of each replica. Each replica writes them to its `holds.json` too. While core can't read the holds, it deletes nothing.
- **Only keeps more:** a hold never shortens a retention. After its release, the retention deletes what it kept, unless another hold covers it.

**In core's log,** a hold keeps the file with the oldest event it covers and every later file, so that the chain stays whole. A hold on old events can therefore keep a lot. `kigumi_audit_prune_blocked{reason="hold"}` shows it.

**In the sinks,** each batch brings the active holds (`log.holds` in [`audit-sink.v1`](../../spec/capabilities/audit-sink.v1/openapi.yml)), and each change is an event. A sink hears of a hold at once. The audit plugin shows the holds, and keeps what they cover. A storage's own retention, such as S3 Object Lock, is separate: set it there.

## Search it

The log on disk is for keeping. To search, add the [audit plugin](https://kigumi.sadman.xyz/kigumi-plugins). It is a sink that keeps recent weeks in its own store, and checks each event's place in the chain as it arrives. You get an **Audit** page, an **Audit** tab on catalog entities, and these commands:

```sh
kigumi audit query --since 24h --type 'core.session.*'            # the newest 50; --limit for more
kigumi audit query --entity component:default/payments --json     # one event per line, for jq
kigumi audit tail --outcome denied                                # follow new ones
```

With `audit.event.read` you see every event. Without it, you see only what you did yourself. Reading others' events, and every export, is recorded too.

### Export for an auditor

```sh
kigumi audit export --bundle --from 2026-10-01T00:00:00Z --to 2027-01-01T00:00:00Z -o q4.tar.gz
tar xzf q4.tar.gz
kigumi audit verify --key audit-key.pub audit/kigumi-1    # audit/<instance>, with your own copy of the key
```

The bundle has every event of the time span, up to the checkpoint that signs it, and the public keys. [Compliance](../compliance.md#evidence-for-an-audit-period) lists the rest of the evidence.
