# SDKs

Libraries for writing kigumi plugins, one directory per language. They are
optional: the plugin protocol is plain HTTP, and every SDK only wraps it.

| Directory | Module | Packages |
|---|---|---|
| [`go/`](go) | `kigumi.sadman.xyz/kigumi-plugins/sdk/go` | `authz`: ask `permission.v1` whether the user may do something, batched and fail-closed; no provider means permissions are off. `logs`: log the way core reads it. `editurl`: edit link patterns for sources. `entitymatch`: the entity matches of catalog-entity-ui.v1, with `not` |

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

## `logs`

```go
logs.Setup(os.Stderr, os.Getenv)                       // JSON lines at KIGUMI_LOG_LEVEL, as the default logger
hs := &http.Server{Handler: logs.Middleware(handler)} // each request's X-Request-Id in its context

slog.InfoContext(r.Context(), "entity saved", "ref", ref) // logged with request_id
```

Core reads each line as a record, at its level, and logs it with the plugin's
name. Log with the request's context so a request can be followed from
core's log line into the plugin's.

## `editurl`

```go
p, err := editurl.Parse(cfg.EditURL, "branch", "line") // {path} and the placeholders this source fills
if err != nil {
	return fmt.Errorf("invalid editUrl: %w", err)
}
doc.EditURL = p.Expand("catalog/teams/org.yaml", map[string]string{"branch": "main", "line": "12"})
```

A pattern must be an `http` or `https` URL without credentials, contain
`{path}`, and have its placeholders after the host. Values keep their slashes
and are otherwise escaped, so they are safe in the path and in the query.

## `entitymatch`

```go
// In the config: a match the admin wrote, checked and in the configSchema.
if err := cfg.Match.Check(); err != nil {
	return fmt.Errorf("invalid match: %w", err)
}
schema["match"] = entitymatch.Schema("Entities that get the tab")

// Serving the extensions: send not only to a catalog that applies it.
m := cfg.Match.Exclude(entitymatch.Match{Kinds: []string{"Documentation"}})
if !entitymatch.Supports(r, "not") { /* leave the tab out, or fall back */ }

// On the plugin's own API: the same rule the catalog applies.
ok := m.Matches(entitymatch.Entity{Kind: e.Kind, Type: specType, Annotations: e.Metadata.Annotations})
```

An extension's answer depends on the catalog's `Kigumi-Match` header, so make
its ETag depend on it too.
