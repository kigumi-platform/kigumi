# Audit sinks

A sink keeps a second copy of the [audit log](audit.md) away from the host, where whoever runs core can't change it. It can be object storage with a retention lock, a syslog server or a SIEM.

```yaml
plugins:
  - name: audit-sink-s3
    config: { bucket: kigumi-audit, objectLock: { mode: compliance, retainDays: 2555 } }
audit:
  sinks:
    - plugin: audit-sink-s3
      maxDelay: 30m
      batchWait: 1m
```

Then check that it takes events:

```sh
kigumi plugins status core    # AuditSinksCurrent must be True
```

| Send to | Plugin |
|---|---|
| S3, or storage like it such as MinIO | `audit-sink-s3` |
| A syslog server | `audit-sink-syslog` |
| Splunk, Elastic, OpenSearch, Datadog, or any log service over HTTP | `audit-sink-http` |
| A page to search in kigumi | The [audit plugin](audit.md#search-it) |

## What a sink gets

- **Only the sinks you name.** Core sends nothing to a plugin that isn't in `audit.sinks`, and logs a warning about it. Installing a plugin never gives it the audit log.
- **Every event,** checkpoints included, in order from the first, exactly as core wrote it. The checkpoints' public keys come too, so you can check a sink's copy without core.
- **Again, when it fails.** Core never skips an event. It sends the same ones again, waiting longer each time, up to a minute.
- **Sometimes twice,** after a crash. Events with the same instance and seq are the same event.

One slow sink holds up neither the log nor the other sinks. Core remembers how far each one is in `<audit.dir>/<instance>/sinks/<plugin>.json`.

## When a sink falls behind

`kigumi_audit_sink_lag_events` and `kigumi_audit_sink_delay_seconds` show how far behind each sink is. The log keeps the files a sink still needs.

**With `maxDelay`,** core also refuses actions. Once the oldest event a sink hasn't taken is older than that, actions that must be recorded get `503 audit_unavailable` until the sink catches up. This applies with `audit.onFailure: refuse`.

**Don't move old files away** while a sink still needs them. It gets stuck, and core logs that the event isn't in the log. Wait until `kigumi_audit_sink_lag_events` is low.

## Add a sink later

It gets the whole log, from the first file. To start from now instead, write its cursor file before you name it in `audit.sinks`:

```json
{"seq": 1842}
```

The number is the last event's `emitter.seq`. The file is `<audit.dir>/<instance>/sinks/<plugin>.json`.

## When core stops

Core stops the sinks after the other plugins. First it sends them what is left, the last checkpoint included, without waiting for `batchWait`. It gives them 10 seconds. The rest stays in the log and goes out when core starts again.

Give core enough time to shut down, such as with `terminationGracePeriodSeconds` on Kubernetes.

## Sending to a SIEM

Most SIEMs and security data lakes take the Open Cybersecurity Schema Framework (OCSF). Set `schema: ocsf` on the sink, and it sends each event as an OCSF 1.1.0 event:

```json
{"class_uid":3002,"class_name":"Authentication","activity_id":1,"type_uid":300201,"severity_id":2,"status_id":1,
 "time":1797674400000,"user":{"uid":"user:default/alice","name":"alice"},"metadata":{"version":"1.1.0","event_code":"core.session.signin",...},
 "unmapped":{"kigumi":{"schemaVersion":1,"id":"01J...","type":"core.session.signin",...,"hash":"sha256:..."}}}
```

- **To write rules,** match on `class_uid`, `type_uid` and `status_id`, as for any OCSF source. `metadata.event_code` is kigumi's own type. [Audit events](../audit-events.md#ocsf-output) has the mapping of each class.
- **Nothing is lost.** `unmapped.kigumi` is the whole event as core wrote it. `kigumi audit verify` can check a file of OCSF events from it.

The default, `schema: kigumi`, sends events as core wrote them. Keep your archive that way, and send OCSF to tools that search.

### Keep an archive and feed a SIEM

Run the same sink twice, under two names:

```yaml
plugins:
  - name: audit-sink-s3
    config: { bucket: kigumi-audit, objectLock: { mode: compliance, retainDays: 2555 } }
  - name: audit-sink-s3-ocsf
    run: ./kigumi-plugins/audit-sink-s3/bin/audit-sink-s3
    config: { bucket: kigumi-audit-ocsf, schema: ocsf }
audit:
  sinks:
    - plugin: audit-sink-s3
    - plugin: audit-sink-s3-ocsf
```

### Which settings for which SIEM

| SIEM | Plugin | Settings |
|---|---|---|
| Splunk | [`audit-sink-http`](https://kigumi.sadman.xyz/kigumi-plugins/audit-sink-http) | `format: splunk-hec`, `schema: ocsf`. Events have the sourcetype `kigumi:audit:ocsf` |
| Elastic, OpenSearch, Datadog | `audit-sink-http` | Their `format`, `schema: ocsf` |
| Amazon Security Lake | `audit-sink-s3` | `securityLake` |
| Athena and other data lakes | `audit-sink-s3` | `format: parquet`. One table per class, partitioned by `eventDay` |
| Microsoft Sentinel | `audit-sink-syslog` or `audit-sink-http` | [See below](#microsoft-sentinel) |

**Amazon Security Lake:** the sink writes Parquet OCSF events to three custom sources, one for each class kigumi writes. These are Authentication (3002), Account Change (3001) and API Activity (6003). It writes with each source's provider role. The plugin's README has the steps.

### Microsoft Sentinel

Sentinel reads OCSF as plain JSON; it has no OCSF parser of its own. There are two ways in:

- **Syslog:** send with `audit-sink-syslog` to a Linux forwarder that runs the Azure Monitor Agent. Events arrive in the `Syslog` table. Parse the message with `parse_json`.
- **HTTP:** send with `audit-sink-http` and `format: jsonl` to a collector such as Fluent Bit or Logstash. The collector holds the credentials of the Logs Ingestion API, and writes to a custom table. The sink itself only sends a bearer token from a file, and can't get Microsoft Entra tokens.
