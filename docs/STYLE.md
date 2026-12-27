# Writing docs

People read these docs to get something done. Write for someone who is new to kigumi and in a hurry.

## Rules

- **Start with what the reader wants.** "To restart a plugin, run…", not "The restart command ends the process…".
- **Example first, rules after.** A reader copies the example and reads on only when it doesn't fit.
- **One idea per sentence.** Aim for 15 to 20 words. If you need a semicolon or a bracket, write two sentences.
- **One subject per paragraph.** Make three or more items a list.
- **Say "you".** Use everyday words, and explain a term the first time.
- **Link, don't copy.** Limits and fields live in the contracts and schemas. Say what they are for, and link.
- **Put a rule where its reader looks for it.** Don't add it to the end of the nearest paragraph. If a section grows past a screen, split it.
- **Name the kind of page.** A tutorial teaches, a guide solves one task, a reference lists everything. Don't mix them.
- **Give a new page its place in the menu,** in `mkdocs.yml`, where its reader looks for it. Link it from the section's Overview page too: `make docs-lint` checks both.

## Before and after

Before:

```text
An unknown answer or no answer leaves what core knew in force up to ownerMaxIdle; whatever the answer, core asks again only after another ownerRefresh.
```

After:

```text
No answer counts as unknown: core keeps what it had, up to ownerMaxIdle.
Core asks again only after another ownerRefresh.
```

## Diagrams

Draw one when parts or steps are hard to follow in words. Use Mermaid, which GitHub and kigumi's docs both show.

- **One idea per diagram.** If it has more than about 12 boxes, split it or leave things out.
- **Draw from top to bottom,** with `flowchart TB`. A wide diagram has to be scrolled.
- **Keep lines short.** Break a label with `<br/>`, and put details in the text below.
- **Give each box a colour by what it is,** such as `core("kigumi core"):::core`. The colours work in the light and the dark theme.

| Class | For |
|---|---|
| `user` | People, browsers and clients |
| `core` | Core, and decisions |
| `plugin` | Any plugin, and the catalog |
| `signin` | Sign-in |
| `platform` | Permissions, UI and telemetry |
| `workflow` | Workflows and their engines |
| `docs` | Docs |
| `data` | Databases, files and other stores |
| `ext` | What kigumi doesn't run |
| `ok`, `warn`, `bad` | How something ends |

Copy the lines of the classes you use to the end of the diagram:

```text
classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
classDef docs fill:#0d94881f,stroke:#0d9488,stroke-width:1.5px
classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
classDef ok fill:#16a34a2e,stroke:#16a34a,stroke-width:1.5px
classDef warn fill:#d977062e,stroke:#d97706,stroke-width:1.5px
classDef bad fill:#dc26262e,stroke:#dc2626,stroke-width:1.5px
```

In a sequence diagram, put each participant in a `box` with the same colour: `box rgba(59,130,246,0.1)` for core.

## The check

`make docs-lint` runs with `make test`. It fails on:

| What | Limit |
|---|---|
| A sentence | 35 words |
| A table cell | 50 words |
| A paragraph or list item | 90 words |
| A link in this repository | Its file and heading must exist |
| A line of a label in a Mermaid flowchart or sequence diagram | 42 characters |
| A flowchart | From top to bottom, with the colours above |

Code counts as one word, and code blocks don't count, apart from diagrams.

Older pages have more than that. `docs/lint-floors.txt` holds how many each one still has, and a page can't get more. When you fix some, run `make docs-lint-update` and commit the file: the numbers only go down.

Some pages are generated. Fix the text in the schema or contract it comes from.
