# Testing

The contracts can test your plugin. They check every answer your tests get against the documents, so your plugin and its documents can't drift apart.

## In Go

```go
var contracts = plugintest.New(testToken).
	Provides("catalog.v1").
	API("/catalog", openapiDoc)

func TestMain(m *testing.M) { os.Exit(contracts.Main(m)) }
```

Send every test request through the wrapped handler:

```go
contracts.Handler(srv).ServeHTTP(rec, req)
```

The tests now fail when:

- an answer has a field its document doesn't name
- an answer under `/api` has no document at all
- no test calls a documented operation
- the manifest has no [`whenDown`](capabilities.md#when-a-provider-is-down) for a capability it uses

An operation marked `x-kigumi-optional: true` needs a test only if you serve it.

The package is `plugintest` in the module `kigumi.sadman.xyz/kigumi/spec`. It doesn't pull in core.

## Permission checks

Some contracts say which permission a provider must check for each operation (`x-kigumi-requires`). Wrap the fake core your tests run against:

```go
core := httptest.NewServer(contracts.Core(fakeCore))
```

The tests then see what your plugin asks. They fail when it answers a caller (`X-Kigumi-Identity`) with `2xx` without asking for one of those permissions first.

- With `each: item`, it must ask for every item in the answer. An empty list needs no check.
- When your fake permission plugin answers that it is not installed, nothing is required.
- For such a contract, the tests fail without `Core`.

## Your README

```go
var contracts = plugintest.New(testToken).Config("README.md")
```

This compares the README's `## Configuration` section with your `configSchema`. Every option must be there in backticks, to two levels deep, such as `entityPage.layouts`. Every row of its tables must name an option that exists.

## Your API document

It follows the same rules as the contracts:

- Every `4xx` and `5xx` uses the shared [`Error`](requests.md#errors) schema. Mark one that reports a state instead, such as a `503` from a readiness check, with `x-kigumi-not-error: true`.
- `<placeholders>` in descriptions go in backticks, or they don't show.

## In any language

Core can check a running plugin. Set this in the kigumi.yml of your end-to-end tests:

```yaml
server:
  contractCheck: enforce
```

It checks the same things, except that a field the document doesn't name passes: your plugin can be newer than core. See [Configuration](../configuration.md).
