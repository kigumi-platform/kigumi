# Badges

A badge is a count or a short word beside a sidebar item, a top bar icon or an entity page's tab. It can show how many runs are going, or that the last deployment failed.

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
{"items": {"running": {"count": 2, "tone": "info", "label": "2 runs in progress"}}}
```

| Field | Meaning |
|---|---|
| `count` | A number. More than 99 shows as 99+. |
| `text` | A word instead of a count, at most 16 characters. |
| `tone` | One of the UI kit's tones. |
| `color` | A named colour of the UI kit in place of the tone's, such as `gold`. For a badge that names a level, which is neither good nor bad news. Send a `tone` too. |
| `label` | The same in words, for the tooltip and screen readers. |

- Leave out a badge with nothing to show.
- Count only what the person can see.
- Answer quickly. After a second, the page goes on without yours.

## Choose where it shows

You set the default for your own items:

- **Sidebar:** `ui.nav.badge: <id>`, a global badge.
- **Top bar:** `badge: <id>` on the item in `ui.header`.
- **Entity tab:** `badge: <id>` on the tab, in `catalog-entity-ui.v1`.

The operator can choose another plugin's badge, or none. For the sidebar that is `plugins[].nav.badge` in kigumi.yml. For a tab it is `badge` in the catalog's layout.

## Keep it up to date

Pages ask again every few minutes, and soon after a [browser event](events.md#events-for-browsers) about the same entity or person. If you already publish one when the count changes, you are done.

If not, put `badge.changed.v1` in `events.provides`. Publish it when the badge changes, with the entity or the person as `subject`.
