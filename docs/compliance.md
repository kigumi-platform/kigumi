# Compliance

For teams working to SOC 2 or ISO/IEC 27001, or under privacy law such as the GDPR.

| You want to | Read |
|---|---|
| Know what kigumi covers and what stays with you | [What kigumi does and what you do](#what-kigumi-does-and-what-you-do) |
| Match kigumi to a control | [Control mapping](#control-mapping) |
| Collect evidence for an auditor | [Evidence for an audit period](#evidence-for-an-audit-period) |
| Review who has access | [Access reviews](#access-reviews) |
| Judge how well the audit log resists tampering | [Threat model of the audit trail](#threat-model-of-the-audit-trail) |
| Handle a request about personal data | [Privacy](operations/privacy.md) |

## Wording

Auditors certify organisations, never software. kigumi supports your controls, and your auditor judges whether you meet them.

- **Say** that kigumi "supports" SOC 2 and ISO 27001 controls, is "built for" audits, or "gives evidence for" a control.
- **Never say** that kigumi or a plugin is "compliant" or "certified". A test fails on such wording in these docs, and `make docs-check` does the same for the plugins'.

## What kigumi does and what you do

| kigumi | You |
|---|---|
| Asks your identity provider who someone is, and keeps sessions short and limited | Run the identity provider: multi-factor sign-in, joiners and leavers, password rules |
| Denies what no policy grants. Records every denial, and the grants you name | Write the policies, review them as code, and review who holds what |
| Records who did what in a signed chain, and sends it to the sinks you choose | Keep a copy away from the host, for as long as your auditors and the law ask |
| Reports problems with the audit log, a sink or a plugin | Act on the alerts and notifications, with someone on call |
| Records each load of its configuration, with its security settings before and after | Keep `kigumi.yml` in git and review its changes |
| Gives each plugin its own credential, limited like any caller's | Choose which plugins to trust, and run the others in [their own containers](operations/trusting-plugins.md) |
| Builds reproducible images with an SBOM and provenance | Scan and sign the images you deploy, and patch the hosts |

## Control mapping

Each row shows what kigumi does for a control, and where to find the evidence. Only controls kigumi helps with are here. Your auditor maps your whole system.

### SOC 2

These are the Common Criteria of the 2017 Trust Services Criteria.

| Criterion | What kigumi does | Evidence |
|---|---|---|
| CC6.1 Logical access | Authenticates every request and checks permissions. Nothing is granted without a policy. Plugins get only the capabilities they declare. See the [security model](architecture.md#security-model) | Policies in your catalog's git; `core.permission.check` events; the trust root in `GET /_kigumi/status` |
| CC6.2 Granting and removing access | Takes users and groups from your identity provider. [Removed users](#when-someone-leaves) lose access | `core.session.*` events; the API tokens' history |
| CC6.3 Role-based access, least privilege | Keeps roles and bindings as catalog entities, reviewed like code. A plugin acting for a person gets only the permissions it declared. Undeclared permissions are denied | Policy files and their git history; grants of `audit.sensitivePermissions` in the audit log |
| CC6.6 Access from outside | Believes a caller's address only through `server.trustedProxies`. Limits request rates. CI jobs exchange their platform's token for one that lasts an hour, instead of keeping secrets | Access log; `core.serviceaccount.assume` events |
| CC6.7 Moving data out | Sends events out only through [plugins you allow](#when-events-leave-kigumi) | `plugins.exportEvents` in `core.config.load` events; `core.serviceaccount.assume` events, one for each subscription |
| CC7.1 Detecting changes | Records the security settings that changed at each load of `kigumi.yml`, before and after | `kigumi audit query --type core.config.load` |
| CC7.2 Monitoring | Provides an audit log, metrics, [alerts with runbooks](operations/alerts.md) and [health notifications](operations/monitoring.md#health-notifications) | `monitoring/prometheus/kigumi-rules.yml`; alert history in your Alertmanager |
| CC7.3 Evaluating events | Searches the audit log by person, entity, type and outcome, on the Audit page or with `kigumi audit query` | Saved queries and exports |
| CC7.4 Responding to incidents | Lets you end a person's sessions, revoke a leaked API token and place a legal hold on the evidence | `core.session.revoke` and `core.audit.hold.create` events |
| CC8.1 Change management | Keeps changes to their windows with workflows and their run gate. Records deployments for each entity. Configuration and policies change through git | Run gate answers in core's log (`workflow run gate`); the Deployments tab; git history |

### ISO/IEC 27001:2022 Annex A

| Control | What kigumi does | Evidence |
|---|---|---|
| 5.15 Access control | As SOC 2 CC6.1 | As CC6.1 |
| 5.16 Identity management | Keeps one identity per person from your provider, and ties each name to one provider account. A team in the catalog owns each service account | The catalog's User, Group and ServiceAccount entities |
| 5.17 Authentication information | Stores only hashes of passwords (auth-basic) and keyed hashes of API tokens. Secret scanners can recognise the tokens. The catalog names secrets but never holds them | auth-token's leak reports; `core.session.signin` events |
| 5.18 Access rights | Keeps grants as code, reviewed in git. Records every denial and the sensitive grants. There is no review report yet: see [Access reviews](#access-reviews) | Policy files; `core.permission.check` events |
| 5.28 Collection of evidence | Exports signed bundles that an auditor can check with only your public key. Legal holds keep what a case needs | `kigumi audit export --bundle`; `kigumi audit verify` |
| 5.33 Protection of records | Signs a hash chain at checkpoints. Copies it away from the host, such as to S3 with Object Lock. Deletes nothing that a sink hasn't taken | `kigumi audit verify`; core's `Audit*` conditions |
| 5.34 Privacy and protection of personal data | Can keep less (`audit.sourceIp`), lets people export their own events, and can restrict a person's events. See [Privacy](operations/privacy.md) | `audit.restriction.*` events; your records of processing |
| 8.2 Privileged access rights | Asks you to confirm the trust root in `kigumi.yml`. Restarting plugins and placing holds are separate permissions. Risky actions need a recent sign-in | `core.plugin.restart` and `core.config.load` events |
| 8.5 Secure authentication | Signs people in through your provider. Sessions end when idle or too old. Making an API token needs a fresh sign-in | `auth.sessions` settings in `core.config.load` events |
| 8.13 Information backup | Documents [what to back up](operations/backup.md), and how to restore without breaking the chain | Your backup records; `kigumi audit verify` of a backup |
| 8.15 Logging | Keeps an [audit log](operations/audit.md), with rules for what is recorded, how it is protected and how long it is kept | The log, its sinks, `kigumi audit verify` |
| 8.16 Monitoring activities | As SOC 2 CC7.2 | As CC7.2 |
| 8.32 Change management | As SOC 2 CC8.1 | As CC8.1 |

### When someone leaves

When your identity provider removes a user, they lose their sessions and API tokens within the refresh interval (auth-oidc's `lookup`). API tokens also stop when nobody has seen their owner for `auth.credentials.ownerMaxIdle`.

### When events leave kigumi

An event leaves kigumi only when all of these are true:

- `kigumi.yml` lets the plugin export events (`plugins[].exportEvents`).
- The event's publisher marks its type as one that may leave.
- The service account that receives it holds the type's permission on the event's entities.

## Evidence for an audit period

For each period, such as a quarter, someone with `audit.export.create` collects:

1. **The signed audit log.** The auditor checks it with only your public key:

   ```sh
   kigumi audit export --bundle --from 2026-10-01T00:00:00Z --to 2027-01-01T00:00:00Z -o q4.tar.gz
   kigumi audit verify --key audit-key.pub audit/kigumi-1   # after unpacking it
   ```

2. **Configuration changes,** with the git history of `kigumi.yml` to show who made them:

   ```sh
   kigumi audit export --type core.config.load --from 2026-10-01T00:00:00Z --to 2027-01-01T00:00:00Z -o config.jsonl
   ```

3. **Denied access,** with the git history of your policies:

   ```sh
   kigumi audit export --type core.permission.check --outcome denied --from 2026-10-01T00:00:00Z --to 2027-01-01T00:00:00Z -o denied.jsonl
   ```

4. **Sign-ins and ended sessions:**

   ```sh
   kigumi audit export --type 'core.session.*' --from 2026-10-01T00:00:00Z --to 2027-01-01T00:00:00Z -o sessions.jsonl
   ```

5. **Legal holds and restrictions:**

   ```sh
   kigumi audit hold list --all
   kigumi audit restriction list --all
   ```

6. **Health of the audit log:** the output of `kigumi status`, and your alert history for the `KigumiAudit*` alerts.

Use `export` for evidence, not `query`: a query stops at 50 events unless you raise `--limit`. The audit log records each export, so it also shows who collected what.

## Access reviews

kigumi has no access review report yet. Until then, use what is there:

- **Who may do what:** the Roles and RoleBindings in your catalog's git, and each group's members in the catalog.
- **What was used:** `core.permission.check` events for denials, and for grants of the permissions in `audit.sensitivePermissions`.
- **Who can still get in:** each person's sessions (`GET /_kigumi/sessions`, with `core.sessions.manage`) and API tokens (auth-token's page).

Record the outcome, and the changes it led to, as a change to the policies in git.

## Threat model of the audit trail

This covers an event's whole life, from core writing it to an auditor checking it.

### Someone changes the log

| Threat | Defence | What remains |
|---|---|---|
| Someone with access to the disk edits or deletes an event | Each event holds the hash of the one before, and checkpoints sign the chain. `kigumi audit verify` fails on a change or a gap | Events since the last checkpoint aren't signed yet (`audit.checkpoint.interval`). `verify` shows how many |
| They sign the changed chain again | The key comes from a secret store (`audit.signingKeyFile`). Sinks already hold the original, out of reach of the host | With the default key in `audit.dir`, whoever can write the log can sign it |
| Someone deletes the oldest files to hide the start | Retention first writes a `core.audit.prune` event. `verify` fails on a late start without one | None |
| Someone changes the audit plugin's store | The plugin checks each event's place in the chain as it arrives. Bundles are checked from the signed lines, not from the store's columns | The Audit page shows what its database holds. For evidence, check a bundle |
| Someone restores core's log from an older backup | The audit plugin reports a different event under a known number. The [restore steps](operations/backup.md#restore) start a new instance | Events between the backup and the loss are only in the sinks |

### Events are not recorded

| Threat | Defence | What remains |
|---|---|---|
| Someone shortens the retention, or lets actions go unrecorded | `core.config.load` records the `audit.*` settings before and after | This records the change but doesn't prevent it. Review changes to `kigumi.yml` |
| The log can't write, because of a full disk or an attack | With `audit.onFailure: refuse`, core refuses actions it can't record. `audit.maxSize` stops the log before the disk is full. Alerts fire | Signing out still works, unrecorded, so that nobody stays signed in |
| A sink is down or loses events | Core tracks each sink and skips nothing. With `maxDelay`, it refuses actions when a sink is too far behind. Alerts fire | A sink can accept events and then lose them. Give it its own retention lock |

### The record misleads

| Threat | Defence | What remains |
|---|---|---|
| A plugin forges events | Plugins report events to core, which writes them and names the plugin in `emitter.reporter`. No plugin can write as core or as another plugin | A plugin can report false events of its own |
| An admin hides someone's actions | Nobody can restrict their own events, and every restriction is recorded. The signed log and bundles keep the originals | Admins can read the audit log. Grant `audit.event.read` to few people |
| The host's clock is wrong | The chain orders events, not their time | Times come from the host. Keep its clock synchronised |

## Not covered yet

- **Access reviews:** no report or campaigns with sign-off. See [Access reviews](#access-reviews).
- **Several core replicas:** they need a shared store, which isn't built yet. See [Single host and HA](operations.md#single-host-and-ha).
- **Signed images and blocking a release on scan findings:** the images carry an SBOM and provenance ([containers](containers.md)). Signing needs your CI and registry.
