# How much CPU and memory kigumi needs

Find your size here to start with. Then watch the real numbers and adjust.

| Entities | CPUs | Memory limit |
|---|---|---|
| 1,000 | 1 | 1.5 GB |
| 10,000 | 2 | 2 GB |
| 50,000 | 4 | 4 GB |

This is for one replica of core and the 18 plugins it runs in [the test below](#what-we-measured), with up to 200 people at once. Fewer plugins need less. PostgreSQL is not in it. Each [further replica](high-availability.md) needs the same again.

## What we measured

A made-up company, with everyone opening pages, searching and following links. Each person reads for 1 to 3 seconds between two pages. "95 of 100" is the time within which 95 of 100 pages and searches were there.

| | 1,000 entities | 10,000 entities | 50,000 entities |
|---|---|---|---|
| 200 people, 95 of 100 | 13 ms | 14 ms | 33 ms |
| 500 people, 95 of 100 | 13 ms | 17 ms | 283 ms |
| Requests that failed | 0 | 0 | 0 |
| CPUs busy with 200 people | 0.5 | 0.7 | 1.5 |
| The whole catalog is there after a start | 1 s | 2 s | 8 s |
| Every entity has its first scorecard result | 15 s | 17 s | 64 s |
| Most memory, core and plugins | 900 MB | 1.2 GB | 2.5 GB |

A changed entity showed within 13 seconds at every size. The catalog reads its sources every 10 seconds, which is part of that.

**With the end-of-life plugin,** which came later, the most memory was 905 MB with 1,000 entities and 3.1 GB with 50,000. It knew how long everything that runs is supported 9 seconds after a start, and 152 seconds with 50,000 entities. The limits above still fit.

**The first page is the slow one.** Kigumi then works out what the person can see, and keeps it for up to 10 minutes. It does so again when the rules change. When 270 people opened their first page within 3 seconds, 95 of 100 had it in:

| 1,000 entities | 10,000 entities | 50,000 entities |
|---|---|---|
| 12 ms | 36 ms | 4.0 s |

The company of 1,000 entities has fewer people, so 60 opened their first page there. With 50,000 entities, more CPUs make this shorter.

**The disk matters with many people.** Kigumi writes the audit log to disk before it answers, so that nothing goes unrecorded. The disk in this test took 1 to 2 ms for such a write. When it took 4 to 9 ms, 95 of 100 pages for 500 people took about three times as long, with 10,000 entities. First pages wait the longest. Use a fast SSD for core's data directory and PostgreSQL.

**Two replicas** met the same goals with 10,000 entities and 200 people. They shared the same four CPUs, so 95 of 100 took 18 ms. On machines of their own, each has its own CPUs.

It ran on a laptop with an Intel Core Ultra 7 258V, in performance mode with the charger connected. Kigumi and PostgreSQL had four of its CPUs, and the test had the others. There was no network in between, so add yours. To run it on your machine, see [the load test](https://github.com/kigumi-platform/kigumi-plugins/tree/main/examples/load).

## The catalog

The catalog keeps every entity in memory, so pages and searches answer fast. This is the most each process took in the test, with files read by `catalog-source-fs`:

| Entities | `catalog` | `catalog-source-fs` | Core |
|---|---|---|---|
| 1,000 | 80 MB | 35 MB | 105 MB |
| 10,000 | 310 MB | 85 MB | 120 MB |
| 50,000 | 1.35 GB | 340 MB | 125 MB |

Your entities can be larger, and take more. In a container of its own, give the catalog about twice the number for your size: a reload briefly holds the old catalog and the new one.

## Many people behind one address

Until someone signs in, [the rate limit](../configuration/server.md#rate-limits) counts them by address: 300 requests a minute. An office can share one address, so many people who sign in at the same time can meet it. They get `429`. Raise `server.rateLimit.anonymous.perMinute` then.

Behind a load balancer, set [`server.trustedProxies`](../configuration/server.md). Without it, everyone has the load balancer's address.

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
