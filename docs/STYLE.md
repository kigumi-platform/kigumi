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
- **Give a new page its place in the menu,** in `mkdocs.yml`, where its reader looks for it.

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

## The check

`make docs-lint` runs with `make test`. It fails on:

| What | Limit |
|---|---|
| A sentence | 35 words |
| A table cell | 50 words |
| A paragraph or list item | 90 words |
| A link in this repository | Its file and heading must exist |

Code counts as one word, and code blocks don't count.

Older pages have more than that. `docs/lint-floors.txt` holds how many each one still has, and a page can't get more. When you fix some, run `make docs-lint-update` and commit the file: the numbers only go down.

Some pages are generated. Fix the text in the schema or contract it comes from.
