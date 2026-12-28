# My plugin

A [kigumi](https://kigumi.sadman.xyz) plugin.

| File | What is in it |
|---|---|
| `plugin.yml` | The manifest: the plugin's name, its place in the sidebar, what it needs. |
| `main.go` | The server. |
| `page.html` | The page. |
| `main_test.go` | The tests. |

Add it to `kigumi.yml`, with the path from there:

```yaml
plugins:
  - name: my-plugin
    run: ./my-plugin/bin/my-plugin
```

Then run `kigumi dev` where `kigumi.yml` is. It builds the plugin, and builds it again each time you save.

```sh
make build   # bin/my-plugin
make test
```
