# Time zones

People see times in their own zone. Everything kigumi stores or sends to machines is in UTC.

## Set the zones

If most of your company is in one zone, set it once:

```yaml
# kigumi.yml
timezone: Europe/Berlin   # default UTC
```

A team in another region sets its own in the catalog:

```yaml
kind: Group
metadata: { name: tokyo-sre }
spec:
  profile:
    timezone: Asia/Tokyo
```

People choose theirs in **Settings** (user menu), under General.

Until they do, what is sent to them uses `spec.profile.timezone` of their `User` entity. That comes from:

- the entity you wrote in git, which wins;
- the sign-in provider's OIDC claim `zoneinfo`, if `catalog-source-signins` is installed. Many providers send it only after you map it.

**Use zone names, not offsets.** `Europe/Berlin` follows daylight saving time: `CET` in winter, `CEST` in summer. `+01:00` doesn't, so kigumi refuses offsets everywhere. It also refuses `Local`.

## Who sees which zone

The first zone that is set counts:

| What | Zone |
|---|---|
| Times on pages | The person's choice in Settings, else the browser's |
| Sent to a person: inbox, email | Their choice in Settings, else their `User` entity's, else `timezone` in kigumi.yml |
| Sent to a whole group: its email address, a webhook | The `Group` entity's, else `timezone` in kigumi.yml |
| Written once for everyone: status messages, catalog history | `timezone` in kigumi.yml |
| API answers, audit events, events, logs, metrics | Always UTC |

A group's zone never becomes its members' zone. Someone in two groups still reads their own messages in their own zone.

## When the zone is shown

Times on pages are in your zone, which Settings shows. kigumi adds the zone where you could misread a time:

- in messages and status text, such as "Jan 19, 2027, 09:00 CET";
- next to a time you type, such as when a paused schedule resumes;
- on a calendar, such as "Times in Asia/Tokyo";
- in the hour that daylight saving time repeats.

## Schedules

Schedules keep their own zone. A Schedule entity's `timezone`, or the zone of a workflow engine's cron, decides when something runs. `timezone` in kigumi.yml never moves a run.

A workflow's page shows the cron's zone next to it, and the next runs in yours.

When you pause a schedule until a time you choose, that time is in your zone. The schedule resumes at that moment, whatever zone its cron is in.

## What changing a zone does

It changes what people read. It never changes what is stored, signed or sent to machines, so the audit chain still verifies.

## Keep zone data current

Countries change their daylight saving rules. kigumi uses the host's time zone data, or the copy in each binary if the host has none. Update images and hosts for this as you do for security fixes.

## For plugin authors

- **Notifications:** send times as `timestamps`, and name them in the text, such as `{expires}` or `{expires|date}`. Each person then reads them in their own zone. See [`notify.v1`](../spec/capabilities/notify.v1/openapi.yml).
- **Other text for people:** use the Go SDK's `timezone` package, which reads `KIGUMI_TIMEZONE`.
- **Pages:** format times with the UI shell's `time.js`, which uses the person's zone.
- **API fields, events and logs:** keep them in UTC (RFC 3339).
