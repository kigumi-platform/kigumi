# Time zones

kigumi shows people times in their own zone, and keeps every stored and machine-read time in UTC.

## Who sees which zone

| What | Zone |
|---|---|
| Times on pages | The person's chosen zone (**Settings**, General), else the browser's |
| What is sent to a person: inbox, email | Their chosen zone, else their User's `spec.profile.timezone`, else `timezone` in kigumi.yml |
| What is sent to a group as a whole: its email address, a webhook | The Group's `spec.profile.timezone`, else `timezone` in kigumi.yml |
| Text written once for everyone: status messages, catalog history | `timezone` in kigumi.yml |
| API answers, audit events, events, logs, metrics | UTC, always |

A group's zone never becomes its members' zone: a person in two groups reads what is sent to them in their own zone.

## Setting zones

Most companies in one zone set it once:

```yaml
# kigumi.yml
timezone: Europe/Berlin   # default UTC
```

Teams in other regions set their own, in the catalog:

```yaml
kind: Group
metadata: { name: tokyo-sre }
spec:
  profile:
    timezone: Asia/Tokyo
```

People choose theirs in **Settings** (user menu), under General. When they haven't, their User's `spec.profile.timezone` applies to what is sent to them. It comes from:

- a User written in git, which wins;
- the sign-in provider's OIDC `zoneinfo` claim, when it sends one and `catalog-source-signins` is installed. Many providers leave it out unless you map it.

## Rules

- **Zone names, not offsets.** Write `Europe/Berlin`, not `+01:00`. A zone name follows daylight saving time, so the same setting reads `CET` in winter and `CEST` in summer. kigumi refuses offsets and `Local` everywhere: in kigumi.yml, in profiles and in preferences.
- **The zone is shown** wherever a time could be read in the wrong zone: in text sent to people and status messages ("Jan 19, 2027, 09:00 CET"), next to a time you type, such as when a paused schedule resumes, and on a calendar ("Times in Asia/Tokyo"). That includes the hour daylight saving time repeats. Elsewhere on pages, times are in your zone, which Settings shows.
- **Display never changes data.** Changing `timezone` changes what people read, never what is stored, signed or sent to machines. The audit chain verifies the same before and after.
- **Schedules keep their own zone.** A Schedule entity's `timezone`, and the zone of a workflow engine's cron, decide when things run. kigumi.yml's `timezone` never moves a run. A workflow's page shows the cron's zone next to it, and its next runs in yours.
- **A pause ends at the moment you chose.** "Until a time I choose" takes the time in your zone and keeps it as UTC, so the schedule resumes then, whatever zone its cron is in.
- **Keep time zone data current.** Countries change their daylight saving rules. kigumi uses the host's time zone data, and the copy built into each binary where the host has none, so update images and hosts as you would for security fixes.

## For plugin authors

- Send times in notifications as `timestamps`, and write them in the text by name (`{expires}`, `{expires|date}`): see notify.v1. Each recipient then reads them in their own zone.
- For other text people read, use the Go SDK's `timezone` package, which reads `KIGUMI_TIMEZONE`.
- On pages, format times with the shell's `time.js`, which uses the person's zone.
- Keep API fields, events and logs in UTC (RFC 3339).
