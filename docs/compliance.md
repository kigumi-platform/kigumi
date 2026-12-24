# Compliance

How kigumi supports an organisation working to SOC 2 or ISO/IEC 27001, and keeping to privacy law such as the GDPR: which controls it helps with, what evidence it gives an auditor and how to get it, what stays yours to do, and how its audit trail resists those who would change it.

## Wording

Auditors certify organisations, never software. kigumi supports your controls; your auditor judges whether you meet them.

- Say: kigumi "supports" SOC 2 and ISO 27001 controls, is "built for" audits, "gives evidence for" a control.
- Never say kigumi, or a plugin, is "compliant" or "certified". A test fails on such wording in these docs; the plugins' `make docs-check` does the same for theirs.

## What kigumi does and what you do

| kigumi does | You do |
|---|---|
| Asks your identity provider who someone is, and keeps sessions short and limited | Run the identity provider: multi-factor sign-in, joiners and leavers, password rules |
| Denies what no policy grants, and records every denial and the grants you name | Write the policies, review them as code, and review who holds what |
| Records who did what in a signed chain, and sends it to sinks you choose | Keep a copy away from the host, for as long as your auditors and law ask |
| Says when its trail, a sink or a plugin has a problem | Act on the alerts and notifications, with an on-call |
| Records each load of its configuration, with its security settings before and after | Keep kigumi.yml in git and review its changes |
| Runs each plugin with its own credential, scoped like any caller | Choose which plugins to trust, and run untrusted ones in their own containers |
| Builds reproducible images with an SBOM and provenance | Scan and sign the images you deploy, and patch the hosts |

## Control mapping

Each row says what kigumi does for the control, and where its evidence is. The controls are the ones kigumi helps with; your auditor maps your whole system.

### SOC 2

The 2017 Trust Services Criteria, Common Criteria.

| Criterion | kigumi | Evidence |
|---|---|---|
| CC6.1 Logical access | Every request is authenticated by an auth plugin and checked by the permission plugin; nothing is granted without a policy; plugins get only the capabilities they declare ([security model](architecture.md#security-model)) | Policies in your catalog's git; `core.permission.check` events; `GET /_kigumi/status` lists the trust root |
| CC6.2 Granting and removing access | Users and groups come from your identity provider; a user it removes loses sessions and API tokens within the refresh interval (auth-oidc's `lookup`); API tokens of owners not seen stop after `auth.credentials.ownerMaxIdle` | `core.session.*` events; the API tokens' history |
| CC6.3 Role-based access, least privilege | Roles and bindings are catalog entities, reviewed like code; a plugin acting for a person gets only the permissions it declared; permissions a contract does not declare are denied | The policy files and their git history; `audit.sensitivePermissions` grants in the trail |
| CC6.6 Access from outside | Callers' addresses come only through `server.trustedProxies`; rate limits; CI jobs exchange their platform's token for an hour-long one instead of keeping secrets | Access log; `core.serviceaccount.assume` events |
| CC6.7 Moving data out | Events leave kigumi only through a plugin kigumi.yml lets export them (`plugins[].exportEvents`), only the types their publisher marks, and each only to a service account holding the type's permission on its entities | `plugins.exportEvents` in `core.config.load` events; `core.serviceaccount.assume` events, one per subscription |
| CC7.1 Detecting changes | Each load of kigumi.yml records the security settings that changed, before and after | `kigumi audit query --type core.config.load` |
| CC7.2 Monitoring | The audit trail, metrics, alerts and runbooks, and platform health notifications ([health notifications](operations.md#health-notifications), [alerts](operations.md#alerts-and-slos)) | `monitoring/prometheus/kigumi-rules.yml`; alert history in your Alertmanager |
| CC7.3 Evaluating events | The Audit page and `kigumi audit query` search the trail by person, entity, type and outcome | Saved queries and exports |
| CC7.4 Responding to incidents | End a person's sessions, revoke a leaked API token, place a legal hold on the evidence | `core.session.revoke`, `core.audit.hold.create` events |
| CC8.1 Change management | Workflows and their run gate keep changes to their windows; deployments are recorded per entity; configuration and policies change through git | Run gate answers in core's log (`workflow run gate`); the Deployments tab; git history |

### ISO/IEC 27001:2022 Annex A

| Control | kigumi | Evidence |
|---|---|---|
| 5.15 Access control | As SOC 2 CC6.1 | As CC6.1 |
| 5.16 Identity management | One identity per person from your provider; names bound to one provider account; service accounts owned by a team in the catalog | The catalog's User, Group and ServiceAccount entities |
| 5.17 Authentication information | Password hashes only (auth-basic); API tokens stored as keyed hashes, easy for secret scanners to find; secrets referenced by name, never in the catalog | auth-token's leak reports; `core.session.signin` events |
| 5.18 Access rights | Grants as code, reviewed in git; every denial and the sensitive grants recorded. A review report is not built yet: see [Access reviews](#access-reviews) | Policy files; `core.permission.check` events |
| 5.28 Collection of evidence | Signed bundles any auditor checks with your public key alone; legal holds keep what a matter needs | `kigumi audit export --bundle`; `kigumi audit verify` |
| 5.33 Protection of records | A hash chain signed at checkpoints; sinks away from the host, such as S3 Object Lock; retention that deletes nothing a sink has not taken | `kigumi audit verify`; core's `Audit*` conditions |
| 5.34 Privacy and protection of personal data | Less kept (`audit.sourceIp`), people's own exports, restrictions ([privacy](operations.md#privacy)) | `audit.restriction.*` events; your records of processing |
| 8.2 Privileged access rights | The trust root is confirmed in kigumi.yml; restarting plugins and placing holds are permissions of their own; risky actions ask for a recent sign-in | `core.plugin.restart` events; `core.config.load` |
| 8.5 Secure authentication | Sign-in through your provider; idle and absolute session limits; a fresh sign-in for making tokens | `auth.sessions` settings in `core.config.load` |
| 8.13 Information backup | What to back up, and how to restore without breaking the chain ([backup and restore](operations.md#backup-and-restore)) | Your backup records; `kigumi audit verify` of a backup |
| 8.15 Logging | The audit trail: what is recorded, how it is protected, how long it is kept ([audit log](operations.md#audit-log)) | The log, its sinks, `kigumi audit verify` |
| 8.16 Monitoring activities | As SOC 2 CC7.2 | As CC7.2 |
| 8.32 Change management | As SOC 2 CC8.1 | As CC8.1 |

## Evidence for an audit period

For each period, such as a quarter, an admin with `audit.export.create` gathers:

1. **The trail, signed.** An auditor checks it with your public key alone:

   ```sh
   kigumi audit export --bundle --from 2026-10-01T00:00:00Z --to 2027-01-01T00:00:00Z -o q4.tar.gz
   kigumi audit verify --key audit-key.pub audit/kigumi-1
   ```

2. **Configuration changes:** `kigumi audit query --type core.config.load --from 2026-10-01T00:00:00Z --to 2027-01-01T00:00:00Z --json`, with the git history of kigumi.yml for who changed it.
3. **Access decisions:** `kigumi audit query --type core.permission.check --outcome denied --since 2160h --json`, and the git history of your policies.
4. **Sign-ins and ended sessions:** `kigumi audit query --type 'core.session.*' --since 2160h --json`.
5. **Holds and restrictions in force:** `kigumi audit hold list --all` and `kigumi audit restriction list --all`.
6. **Health of the trail:** `kigumi status`, and your alert history for the `KigumiAudit*` alerts.

The exports are recorded in the trail too, so the trail shows who gathered what.

## Access reviews

kigumi has no access review report yet. Until it does, a review uses what is there:

- **Who may do what:** the permission plugin's Roles and RoleBindings in your catalog's git, and each group's members in the catalog.
- **What was used:** `core.permission.check` events, and the grants of the permissions in `audit.sensitivePermissions`.
- **Who still has a way in:** each person's sessions (`GET /_kigumi/sessions`, for those with `core.sessions.manage`) and API tokens (auth-token's page).

Record the review's outcome, and the changes it led to, as a change to the policies in git.

## Threat model of the audit trail

What the trail must withstand, from core writing an event to an auditor checking it.

| Threat | Defence | Left over |
|---|---|---|
| Someone with the host's disk edits or deletes an event | Each event holds the hash of the one before; checkpoints sign the chain; `kigumi audit verify` fails on a change or a gap, and says how many events no checkpoint signs yet | Events after the last checkpoint are unsigned until the next (`audit.checkpoint.interval`) |
| Someone with the disk signs the changed chain again | The signing key mounted from a secret store (`audit.signingKeyFile`); sinks already hold the original, out of the host's reach | With the default key in `audit.dir`, whoever can write the log can sign it |
| Someone deletes the oldest files to hide a start | Retention writes `core.audit.prune` first; verify fails on a start no such event explains | None |
| Someone lowers retention or lets actions go unrecorded | `core.config.load` records `audit.*` settings before and after | The change is recorded, not prevented: review kigumi.yml changes |
| The log cannot write, by a full disk or an attack | With `audit.onFailure: refuse` actions wait until their event is written; `audit.maxSize` stops before the disk does; alerts | Signing out still goes on, unrecorded, so nobody is kept signed in |
| A sink is down or loses events | Cursors per sink; nothing is skipped; `maxDelay` refuses actions when a sink falls too far behind; alerts | A sink that accepts and then loses events: give it its own retention lock |
| A plugin forges events | Plugins report events to core, which writes them naming the plugin as `emitter.reporter`: no plugin writes as core or as another | A plugin can report false events of its own |
| The audit plugin's store is changed | It checks each event's place in the chain as it arrives; bundles verify from the signed lines, not the store's columns | Its page shows what its database holds: check a bundle for evidence |
| Core's log is restored from an older backup | The audit plugin reports a different event under a known seq; the restore runbook starts a new instance | Events between the backup and the loss are only in the sinks |
| An admin hides someone's actions | Restricting your own events is refused, and every restriction is recorded; the signed log and bundles keep the originals | Admins can read the trail: grant `audit.event.read` narrowly |
| The host's clock is wrong | Events are ordered by their chain, not their time | Times come from the host: keep it synchronised |

## Not covered yet

- An access review report and campaigns, with sign-off: see [Access reviews](#access-reviews).
- Several core replicas: every replica needs a shared store, not built yet ([single host and HA](operations.md#single-host-and-ha)).
- Signing images and failing a release on scan findings: the images carry an SBOM and provenance ([containers](containers.md)), signing needs your CI and registry.
