# Badges

A badge is a count or a short word beside a sidebar item, a top bar icon, an entity page's tab or an entity's title. It can show how many runs are going, or that the last deployment failed.

## Serve one

Provide `badge.v1` ([contract](../../spec/capabilities/badge.v1/openapi.yml)) and declare each badge:

```yaml
provides: [badge.v1]
badges:
  - { id: running, scope: entity, title: Runs in progress }
  - { id: unread, scope: global, title: Unread notifications }
```

- **`scope: entity`:** about one entity, for a tab.
- **`scope: global`:** about the person, for the sidebar or top bar.

Pages ask `GET /_kigumi/cap/badge.v1/badges?entity=<ref>`, or without `entity` for the global ones. Answer for the person in `X-Kigumi-Identity`:

```json
{"items": {"running": {"count": 2, "tone": "info", "subject": "Workflow runs", "icon": "rocket", "label": "2 runs in progress"}}}
```

| Field | Meaning |
|---|---|
| `count` | A number. More than 99 shows as 99+. |
| `text` | A word instead of a count, at most 16 characters. |
| `subject` | What the badge is about, at most 24 characters. Every entity badge has one. |
| `icon` | The icon of the subject, one of [kigumi's](https://github.com/kigumi-platform/kigumi-plugins/blob/main/ui-shell/docs/plugin-pages.md#icons). Every entity badge has one. |
| `tone` | One of the UI kit's tones. |
| `color` | A named colour of the UI kit in place of the tone's, such as `gold`. For a badge that names a level, which is neither good nor bad news. Send a `tone` too. |
| `label` | The details, for the hover text and screen readers. Pages put the subject before it: "Workflow runs: 2 runs in progress". Don't start it with the subject. |

- Leave out a badge with nothing to show.
- Count only what the person can see.
- Answer quickly. After a second, the page goes on without yours.

## Make it read like the others

Badges of many plugins stand side by side. They follow the same rules, so that people read them at a glance:

- **Say what it is about** with `subject` and `icon`. Beside an entity's title, the page shows the icon and the state: a shield and "Fix now". On a tab or menu item it shows only "Fix now", because the item's name is the subject. Use the same icon as in your menu item.
- **Write the state in a word or two,** starting with a capital: "Failed", "Fix now".
- **Pick the tone by what people should do:**

  | Tone | When |
  |---|---|
  | `danger` | Act now. |
  | `warning` | Act soon. |
  | `info` | It's going on, and nobody has to act. |
  | `neutral`, with a `color` | A level, such as Gold. |

- **Show nothing when all is well,** unless the badge names a level.

The [plugin test suite](testing.md) fails an entity badge without a subject or an icon, and a text that starts with a small letter.

## Choose where it shows

You set the default for your own items:

- **Sidebar:** `ui.nav.badge: <id>`, a global badge.
- **Top bar:** `badge: <id>` on the item in `ui.header`.
- **Entity title:** the operator picks these, in the catalog's `entityPage.badges`.
- **Entity tab:** `badge: <id>` on the tab, in `catalog-entity-ui.v1`.

The operator can choose another plugin's badge, or none. For the sidebar that is `plugins[].nav.badge` in kigumi.yml. For a tab it is `badge` in the catalog's layout.

## Keep it up to date

Pages ask again every few minutes, and soon after a [browser event](events.md#events-for-browsers) about the same entity or person. If you already publish one when the count changes, you are done.

If not, put `badge.changed.v1` in `events.provides`. Publish it when the badge changes, with the entity or the person as `subject`.
