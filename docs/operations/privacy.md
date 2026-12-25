# Privacy

The audit log holds personal data: who did what, when, and from which address. Privacy law such as the GDPR lets you keep it for security and legal duties. It asks you to keep no more than you need, for no longer than you need.

| You want to | Do this |
|---|---|
| Keep less | [Shorten or drop addresses](#keep-less) |
| Keep it for a shorter time | Set the [retention of each copy](#where-a-persons-data-is) |
| Answer someone who asks for their data | [Export it](#someone-asks-for-their-data) |
| Answer someone who asks to be erased | [Restrict their events](#someone-asks-to-be-erased) |
| Remove data that should never have been there | [Delete the files by hand](#data-that-should-not-be-there) |

This page isn't legal advice. Ask your data protection officer.

## Where a person's data is

| Copy | What it holds about a person | Kept for |
|---|---|---|
| Core's audit log | Their ref, sessions, tokens, address and browser, in each event | `audit.retentionDays`, or longer under a [legal hold](audit.md#legal-holds) |
| Audit sinks | The same | Their own retention, such as S3 Object Lock |
| The audit plugin's store | The same | Its retention rules |
| Core's log and access log | Their ref, and the address and browser as `audit.sourceIp` allows | Your log system's retention |
| Traces and metrics | Nothing. Spans carry no user, and core removes users from browser telemetry | |

Only a copy's retention deletes events.

## Keep less

Set `audit.sourceIp`. It applies to the audit log, core's log and the access log.

- **`truncated`** keeps only the network of an address.
- **`off`** keeps no address and no browser.

## Someone asks for their data

This is GDPR Art. 15. Anyone who is signed in can export what they did themselves, on the Audit page or with:

```sh
kigumi audit export --mine
```

What others did to them can name those others. Answer that part through your data protection officer, with an export for the person:

```sh
kigumi audit export --entity user:default/bob
```

## Someone asks to be erased

This is GDPR Art. 17. The law lets you keep the audit log for your legal duties and claims until its retention ends (Art. 17(3)). Meanwhile, restrict the person's events (Art. 18):

```sh
kigumi audit restriction create user:default/bob --reason "DSR-2026-042"
kigumi audit restriction list
```

The audit plugin then shows a pseudonym instead of the person. It does so on the page, in searches and in exports, for their own events and for others' events about them.

- **Who may:** `audit.restriction.manage`, which nobody has by default. Nobody may restrict their own events, so nobody can hide what they did from reviewers.
- **Recorded:** restricting and lifting are audit events, which name the person only by the pseudonym.
- **Until when:** it covers events up to a cutoff, which is now unless you set `--cutoff`. Someone who still works for you still shows in new events. For this reason, erasure is usually refused while they do.

### What a restriction doesn't do

- **It deletes and changes nothing,** in the plugin's store, core's log or the sinks. `kigumi audit verify` works as before.
- **The signed bundle for auditors** still has the originals. The law keeps them as evidence.
- **It isn't anonymity.** The pseudonym is always the same for a person, so you can still follow their actions. The originals still exist, and someone who guesses who it is could check the guess against the hashes.
- **It doesn't change typed text** that names the person in another way, such as in a reason.

## Data that should not be there

Someone may type a secret or an ID number into a reason. You can't take it out of a signed log. When a court or your data protection officer orders it:

1. Delete the files that hold it, by hand, from core's log and from the sinks.
2. Keep a signed record of why.

`kigumi audit verify` then shows where the chain breaks. There is no button for this, on purpose: an audit log that anyone can cut proves nothing.
