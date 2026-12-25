# Audit options

Core keeps an [audit trail](../audit-events.md): who did what, to which resource, and how it ended. It is on by default. For production, give it a volume, a key of your own and a retention time:

```yaml
audit:
  enabled: true
  dir: /var/lib/kigumi/audit
  instance: kigumi-0
  onFailure: refuse
  signingKeyFile: /run/secrets/audit.key
  retentionDays: 400
  segmentSize: 64MB
  maxSize: 20GB
  checkpoint:
    every: 1000
    interval: 5m
  sourceIp: full
  sensitivePermissions: [core.sessions.manage]
  sinks:
    - plugin: audit-sink-s3
      maxDelay: 30m
      batchWait: 1m
```

Core writes each event to disk before it answers. Each event holds a hash of the one before, and core signs the log regularly. So `kigumi audit verify` finds an event that was changed, removed or moved.

| Key | Default | Meaning |
|---|---|---|
| `audit.enabled` | `true` | `false` turns the trail off. Leave it on in production. |
| `audit.dir` | `<dataDir>/audit` | [Where the log is](#where-the-log-is). |
| `audit.instance` | the host name | This core's name among its replicas. Each has its own log. |
| `audit.onFailure` | `refuse` | What happens [when an event can't be recorded](#when-an-event-cant-be-recorded): `refuse` or `continue`. |
| `audit.signingKeyFile` | made in `dir` | The [key](#signing) that signs the log. |
| `audit.checkpoint` | | [How often core signs](#signing). |
| `audit.retentionDays` | none | Delete events [older than this](#how-long-events-are-kept), 1 to 36500 days. |
| `audit.segmentSize` | `64MB` | Start a new file past this size, `1MB` to `100GB`. |
| `audit.maxSize` | none | The most the log may hold. At least twice `segmentSize`. |
| `audit.sourceIp` | `full` | [How much of a caller's address](#addresses) events hold: `full`, `truncated` or `off`. |
| `audit.sensitivePermissions` | none | Permissions whose [granted checks](#permission-checks) are recorded too. |
| `audit.sinks` | none | Plugins that [keep a copy elsewhere](#copies-elsewhere). |

[Audit log](../operations/audit.md) covers running it: checking the log, legal holds, searching and privacy.

## Where the log is

The log is files of JSON lines in `dir`, one folder per instance. The public keys are under `keys/`, next to the signing key if core made it.

Put `dir` on a volume of its own, so that a full disk elsewhere doesn't stop the log. Two cores must never share an instance name or a folder.

## When an event can't be recorded

This happens when the disk or `maxSize` is full, for example.

- **`refuse`:** the action gets `503 audit_unavailable`, so nothing happens without a record.
- **`continue`:** the action goes on. Core counts it in `kigumi_audit_refused_total`.

If you set `maxSize`, set `retentionDays` too, so that old files go before the log is full.

## Signing

Core signs the log with a checkpoint. Events after the last checkpoint aren't signed yet.

| Key | Default | Meaning |
|---|---|---|
| `audit.checkpoint.every` | `1000` | Sign after this many events, 1 to 1000000. |
| `audit.checkpoint.interval` | `5m` | Sign after this long, if there are new events. `10s` to `24h`. |

`signingKeyFile` is an Ed25519 key in PKCS #8 PEM. Mount it from a secret, apart from the log, so that whoever can write the log can't sign it again. Give the public key to whoever checks the log.

## How long events are kept

Without `retentionDays`, the log keeps everything. With it, core deletes the oldest files once all of these are true:

- their events are older than that many days;
- every sink has taken them;
- a checkpoint signs them;
- no legal hold covers them.

Core first records each deletion in the log, as `core.audit.prune`. That is how `kigumi audit verify` tells it from tampering.

## Addresses

| `sourceIp` | What events hold |
|---|---|
| `full` | The whole address. |
| `truncated` | Its /24 (IPv4) or /48 (IPv6), so it names a network, not a person. Use it where privacy law asks for less. |
| `off` | No address and no user agent. |

Core's log and access log follow the same setting.

## Permission checks

Core records every denied check, but the same one only once in 5 minutes, since pages ask on every load. Granted checks aren't recorded, except for the permissions in `sensitivePermissions`.

## Copies elsewhere

A sink is a plugin that provides `audit-sink.v1`. It sends the log to object storage, a syslog server or a SIEM. Core gives each one every event, in order, from the first.

| Key | Default | Meaning |
|---|---|---|
| `audit.sinks[].plugin` | required | The plugin, by its name in `plugins`. |
| `audit.sinks[].maxDelay` | none | How long the sink may go without taking an event, `1m` to `24h`. |
| `audit.sinks[].batchWait` | `0` | How long to wait for more events before sending a smaller batch, up to `15m`. Shorter than `maxDelay`. |

- **Only named plugins get events.** Installing a sink plugin isn't enough.
- **`maxDelay`:** past it, actions that must be recorded are refused, as when the disk is full. This needs `onFailure: refuse`. Set it if your auditors rely on the copy.
- **`batchWait`:** object storage keeps each batch as an object. Fewer, bigger ones cost less.

See [Audit sinks](../operations/audit-sinks.md) for setting one up.
