# How much memory kigumi needs

Start with 512 MB for core and the plugins it runs, plus what the table below adds. Then watch the real numbers and adjust.

## The catalog

The catalog keeps every entity in memory, so pages and searches answer fast. This is the most each process took on one machine, with files read by `catalog-source-fs`:

| Entities | `catalog` | `catalog-source-fs` |
|---|---|---|
| 1,000 | 60 MB | 30 MB |
| 10,000 | 190 MB | 90 MB |
| 50,000 | 730 MB | 270 MB |

These were small entities, with no other plugins filling them in. Yours can take more. Set the limit to about twice the number for your size: a reload briefly holds the old catalog and the new one.

Core itself took about 40 MB at 1,000 and at 10,000 entities.

## Docs

The docs plugin has two limits you can set, each 256 MB by default:

| Setting | What it holds | When it is full |
|---|---|---|
| `pages.maxSize` | Rendered docs | The docs nobody opened for longest are dropped, and rendered again when opened |
| `index.maxSize` | The search index | Further docs aren't searchable |

With the defaults, plan for about 1 GB. The README of the docs plugin has more.

## Memory limits

Core and the first-party plugins read the memory limit of their container or service when they start. Near it, they free memory more often. This helps with short peaks. It doesn't help when the data itself doesn't fit: the platform then ends the process.

- **Plugins that core runs** share core's limit, and each sees all of it. Give a large catalog or docs plugin its own container, so it can't take core with it.
- **To set the number yourself,** set `GOMEMLIMIT`, such as `GOMEMLIMIT=900MiB`. Core uses it from its environment. For a plugin that core runs, put it in [`plugins[].env`](../configuration/plugins.md#environment-variables).

## Watch it

- `kigumi_plugin_resident_memory_bytes` is the memory of each plugin core runs. For the others, see [Plugins' CPU and memory](metrics.md#plugins-cpu-and-memory).
- The alert [KigumiPluginMemory](alerts.md#kigumipluginmemory) fires over 1 GB. Raise its number if your catalog needs more.
