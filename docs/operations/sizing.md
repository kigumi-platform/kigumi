# How much CPU and memory kigumi needs

Find your size here to start with. Then watch the real numbers and adjust.

| Entities | CPUs | Memory limit |
|---|---|---|
| 1,000 | 1 | 1.5 GB |
| 10,000 | 2 | 2 GB |
| 50,000 | 4 | 6 GB |

This is for one replica of core and the 20 plugins it runs in [the test below](#what-we-measured), with up to 200 people at once. Fewer plugins need less. PostgreSQL is not in it. Each [further replica](high-availability.md) needs the same again.

## What we measured

A made-up company, with everyone opening pages, searching and following links. Each person reads for 1 to 3 seconds between two pages. "95 of 100" is the time within which 95 of 100 pages and searches were there.

| | 1,000 entities | 10,000 entities | 50,000 entities |
|---|---|---|---|
| 200 people, 95 of 100 | 14 ms | 16 ms | 58 ms |
| 500 people, 95 of 100 | 15 ms | 25 ms | 1.5 s |
| Requests that failed with 200 people | 0 | 0 | 0 |
| CPUs busy with 200 people | 0.6 | 0.8 | 2.2 |
| The whole catalog is there after a start | 1 s | 2 s | 8 s |
| Every entity has its first scorecard result | 15 s | 18 s | 67 s |
| How long everything that runs is supported is known | 15 s | 25 s | 156 s |
| Which security problems to fix first is known | 15 s | 50 s | 6 min |
| Most memory, core and plugins | 1 GB | 1.6 GB | 3.9 GB |

A changed entity showed within 13 seconds at every size. The catalog reads its sources every 10 seconds, which is part of that.

**500 people with 50,000 entities** were too many for four CPUs: pages took longer, and 10 of 6,257 requests failed with `503`. Give it more CPUs then, or a second replica on a machine of its own.

**Every image had 100 security problems.** With more, the security plugin takes longer after its first start and needs more memory. It keeps what it found, so a later start only works on what changed.

**The first page is the slow one.** Kigumi then works out what the person can see, and keeps it for up to 10 minutes. It does so again when the rules change. When 270 people opened their first page within 3 seconds, 95 of 100 had it in:

| 1,000 entities | 10,000 entities | 50,000 entities |
|---|---|---|
| 12 ms | 41 ms | 5.1 s |

The company of 1,000 entities has fewer people, so 60 opened their first page there. With 50,000 entities, more CPUs make this shorter.

**The disk matters with many people.** Kigumi writes the audit log to disk before it answers, so that nothing goes unrecorded. The disk in this test took 1 to 2 ms for such a write. When it took 4 to 9 ms, 95 of 100 pages for 500 people took about three times as long, with 10,000 entities. First pages wait the longest. Use a fast SSD for core's data directory and PostgreSQL.

**Two replicas** met the same goals with 10,000 entities and 200 people. They shared the same four CPUs, so 95 of 100 took 18 ms. On machines of their own, each has its own CPUs.

It ran on a laptop with an Intel Core Ultra 7 258V, in performance mode with the charger connected. Kigumi and PostgreSQL had four of its CPUs, and the test had the others. There was no network in between, so add yours. To run it on your machine, see [the load test](https://github.com/kigumi-platform/kigumi-plugins/tree/main/examples/load).

## The catalog

The catalog keeps every entity in memory, so pages and searches answer fast. This is the most each process took in the test, with files read by `catalog-source-fs`:

| Entities | `catalog` | `catalog-source-fs` | Core |
|---|---|---|---|
| 1,000 | 80 MB | 35 MB | 110 MB |
| 10,000 | 320 MB | 90 MB | 170 MB |
| 50,000 | 1.35 GB | 340 MB | 250 MB |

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
