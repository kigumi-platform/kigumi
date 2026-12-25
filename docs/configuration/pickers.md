# Named pickers

A picker is the search box where someone chooses a user, a group or another thing. Pages ask for a picker by name, such as `<kigumi-picker name="user">`. The `pickers` section says which plugin answers, so you can look things up somewhere else without changing the pages.

```yaml
pickers:
  user:
    source: catalog/entity
    params:
      kind: User
  owner:
    source: catalog/entity
    params:
      kind: [User, Group]
```

| Key | Default | Meaning |
|---|---|---|
| `pickers` | see below | Your pickers, by name. A name has lowercase letters, digits and `-`, at most 63 characters. |
| `pickers.<name>.source` | required | The picker that answers, as `<plugin>/<id>`. The plugin must provide `picker.v1`. |
| `pickers.<name>.params` | none | That picker's own parameters. Each is text, or a list when any of several values may match. |

Three names work without any setup: `user`, `group` and `serviceaccount`. They search the catalog for that kind, if the catalog plugin provides `picker.v1`. Set a name to replace it.

## Parameters

- A string with commas is several values, so `User,Group` is the same as the list above. An item in a list can't contain a comma.
- `q` and `limit` belong to the page. You can't set them.
- The page adds no parameters of its own to a named picker. You may have pointed it at a plugin with other parameters.

## If a picker is missing

Core compares each named picker with the plugin's list of pickers once the plugin answers. It leaves out a picker and logs a warning when:

- the plugin has no picker with that id;
- the picker doesn't have one of the parameters;
- a parameter has several values, but takes one.

The other pickers keep working. Core keeps a plugin's list for a minute.

`GET /_kigumi/pickers` lists the named pickers. With the [plugin access check](permissions.md#who-can-open-a-plugin) on, it leaves out those whose plugin the caller can't open.

A plugin that declares `picker.v1` can read the list too. It sends its token and the user's `X-Kigumi-Identity`. A workflow engine does this to check a Workflow's `picker` fields.
