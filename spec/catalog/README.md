# Catalog entity contract

The JSON Schemas of kigumi catalog entities: [entity.yml](entity.yml), for what every kind shares, and [kinds/](kinds), one for each built-in kind's `spec`. [examples/](examples) has a whole document of each kind, with every field, checked against the schemas by `go test`.

What each kind holds, with those documents and every field described, is in the [entity reference](../../docs/catalog-entities.md), made from these files by `go test ./catalog -update` in `spec/`.
