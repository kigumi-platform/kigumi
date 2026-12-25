# Setting keys from environment variables

Every key of `kigumi.yml` can come from an environment variable, as in a container or a Helm chart:

```sh
KIGUMI__SERVER__BASE_URL=https://idp.example.com
KIGUMI__TIMEZONE=Asia/Tokyo
KIGUMI__TELEMETRY__TRACING__ENABLED=true
KIGUMI__PLUGINS__CATALOG__CONFIG__PAGE_SIZE=50
KIGUMI__PLUGINS__AUTH_OIDC__CONFIG__CLIENT_SECRET_FILE=/run/secrets/oidc-client-secret
```

A variable wins over the file. Defaults fill in what neither sets.

## See the result

`kigumi config show` prints the config core runs with. `--origin` adds where each value came from:

```console
$ kigumi config show --origin
server:
    listen: :8080 # default
    baseUrl: https://idp.example.com # KIGUMI__SERVER__BASE_URL
plugins:
    - name: catalog # line 12
      config:
        pageSize: 50 # KIGUMI__PLUGINS__CATALOG__CONFIG__PAGE_SIZE
        clientSecret: <redacted> # line 15 ${CLIENT_SECRET}
```

It hides these values:

- keys with names like secrets, such as `token`, `clientSecret`, `password`, `apiKey` or `headers`, in plugins' `config` too;
- every value of `plugins[].env`;
- values read from a file by a [`_FILE` variable](#read-a-value-from-a-file).

## Names

- **Start with `KIGUMI__`,** and put two underscores between levels. Variables with one underscore, such as `KIGUMI_SERVER`, never set config.
- **Case and underscores in a key don't matter.** `BASE_URL` and `BASEURL` both set `baseUrl`.
- **A plugin goes by its name, not its place in the list.** `KIGUMI__PLUGINS__CATALOG_SOURCE_GIT__...` is the plugin `catalog-source-git`.
- **A name no plugin has adds one.** So variables alone can configure a plugin, which still needs `run` or `url`.

A key the file already has keeps its spelling. A new key is written in camelCase, so `PAGE_SIZE` becomes `pageSize`. Some differ:

| New key in | Variable | Key |
|---|---|---|
| `plugins`, `pickers` | `MY_PICKER` | `my-picker` |
| `plugins[].delegation` | `CATALOG_SOURCE_V1` | `catalog-source.v1` |
| `plugins[].env` | `OTEL_SDK_DISABLED` | `OTEL_SDK_DISABLED`, as it is |

## Values

| For | Write |
|---|---|
| Text | The text as it is. `${NAME}` is not filled in. |
| A boolean | `true` or `false`. |
| A number | The number. |
| A list or an object | JSON, such as `KIGUMI__SERVER__TRUSTED_PROXIES='["10.0.0.0/8"]'`. |
| Anything in a plugin's `config` | What you would write in the file: `50` is a number, `true` a boolean, `{...}` and `[...]` JSON. The rest is text. |

You can set only a whole list, not one item.

## Read a value from a file

Add `_FILE` to a name to read the value from a file, as with Docker and Kubernetes secrets:

```sh
KIGUMI__SERVER__BASE_URL_FILE=/run/secrets/base-url
```

- One line end is dropped. The file can be at most 1 MiB.
- A relative path starts from the working directory.
- If a key's own name ends in `File`, the variable sets that key. `KIGUMI__PLUGINS__SCAFFOLDER__TOKEN_FILE` sets `tokenFile`.

## Setting a key twice

- **An object and a key in it** are combined, in any order. `KIGUMI__SERVER='{"listen": ":9000"}'` with `KIGUMI__SERVER__BASE_URL=...` sets both.
- **Two variables for the same key** are an error, such as `KIGUMI__SERVER__BASEURL` and `KIGUMI__SERVER__BASE_URL`.

## Without a file

With `KIGUMI__` variables set and no config file, the variables are the whole config, and `apiVersion` is `kigumi/v1`. This works for the file `-c` names too, so a container needs no file.

If that config has errors, the message also says that the file is missing. So you notice a file mounted in the wrong place.

## Mistakes

A wrong name or value stops core from starting, as in the file. The error names the variable:

```text
KIGUMI__SERVER__RATE_LIMIT__USER__PER_MINUTE: server.rateLimit.user.perMinute: must be a whole number, got "many"
KIGUMI__SERVER__NOPE: server has no setting NOPE
```

## What is recorded

When core starts, it logs the names of the variables that set keys, never their values.

The audit event `core.config.load` shows which sections changed. Setting or removing a variable counts as a change. A new value in the same variable doesn't, except for keys whose values the event records, such as `auth.sessions.maxAge`.
