# SDKs

Libraries for writing kigumi plugins, one directory per language. They are
optional: the plugin protocol is plain HTTP, and every SDK only wraps it.

| Directory | Module | Packages |
|---|---|---|
| [`go/`](go) | `kigumi.sadman.xyz/kigumi-plugins/sdk/go` | `authz`: ask `permission.v1` whether the user may do something, batched and fail-closed; no provider means permissions are off |

The plugins in this repository use the Go SDK through a `replace` directive in
their `go.mod`:

```
require kigumi.sadman.xyz/kigumi-plugins/sdk/go v0.0.0
replace kigumi.sadman.xyz/kigumi-plugins/sdk/go => ../sdk/go
```

## `authz`

```go
az := &authz.Client{Core: os.Getenv("KIGUMI_CORE"), Token: os.Getenv("KIGUMI_TOKEN")}
ok, err := az.Allowed(ctx, r.Header.Get("X-Kigumi-Identity"), authz.Check{
	Permission: "workflow.run.read",
	Resource:   &authz.Resource{Type: "catalog-entity", Ref: ref, Attributes: entity},
})
if err != nil || !ok {
	// deny: err means the provider could not answer
}
```

`Authorize` asks many checks in one go and reports whether permissions are
enforced at all. Declare `permission.v1` in the manifest's `optional` list and
the permissions you check in its `permissions` list.
