# permission-rbac reference

Configuration in detail, when changes apply, policies kept in the catalog, and the plugin's API.

## Config

- `sources`: array with at least one item: `{"files": {"dir": "<path>"}}` or
  `{"catalog": {"namespaces": ["<ns>", ...]}}` (see below, at most one). A
  relative `dir` is relative to the plugin's working directory. All sources feed
  one policy set, so names must be unique across them.
- `pollInterval`: duration string, default `10s`, minimum `1s`. Files are
  reloaded when any path, size or mtime changed; the catalog source is fetched
  on every poll and reloaded when its documents changed.
- `resourceGrants.allowedPermissions`: array of permission patterns, default
  `[]`. See above.

### When changes apply

No restart is needed. A change to the policy files (or the catalog documents)
is picked up at the next poll, so a decision made by this plugin lags by up to
`pollInterval` (default 10 s). With the catalog source add the catalog
provider's own poll interval (the catalog plugin's `refresh`, default 10 s) before
the change reaches this plugin.

Core caches `plugin.access` answers for 10 s on top of that. A change to
`plugin.access` therefore takes up to `pollInterval` + 10 s (about 20 s with the
defaults). Permissions that plugins check on every request, such as
`catalog.entity.read`, are not cached by core and take up to `pollInterval`.

### Catalog source

The optional catalog source reads Role, RoleBinding and Policy documents as
entities from `catalog.v1`, so policies can be managed in the catalog. The
catalog provider must load these kinds, of the group `rbac.kigumi`
(`apiVersion: rbac.kigumi/v1`); with the catalog plugin set
`extraKindSchemas` to this plugin's `schemas/` directory. An entity becomes the document with
its `kind`, `metadata.name` (and `description`) and `spec`; problems and the UI
show its source as `catalog:<entity ref>` with line `0`.

Only entities of the listed `namespaces` are loaded (each of the kinds
`role.rbac.kigumi`, `rolebinding.rbac.kigumi`, `policy.rbac.kigumi` is listed
for each namespace, 1000 per page; namespaces are lowercase, as in catalog.v1);
entities of other namespaces, should the catalog send them, are left out. An entity of another kind than requested is a
problem and rejects the reload; so does a listing that repeats an entity while
paging. This restriction matters: a catalog is writable by many people, and if any
namespace counted, whoever can create a Role or RoleBinding entity anywhere
could grant themselves access. List only namespaces that few trusted people
can write to, such as `kigumi-system`.

Role, RoleBinding and Policy entities are ordinary catalog entities: under the
starter policy anyone with `catalog.entity.read` can read them, which shows who
holds which role. Restrict them to admins with a deny rule like the one in the
starter set (`kinds: [role.rbac.kigumi, rolebinding.rbac.kigumi, policy.rbac.kigumi]`, `when` the user is not in your
admin group).

The plugin reads the catalog as a system call (no user identity), so catalog
read permissions do not hide these entities from it. If core answers
`404 capability_not_found`, the reload is rejected and the active policies stay
in force, with the problem "catalog source configured but no catalog.v1
provider". If the catalog is unavailable (`503`, timeout, other errors) the
active policies stay in force and the problem is shown. Until a first full load
succeeds, health is `503`.

The catalog may answer before it has read every source (catalog.v1
`complete: false`), such as after a restart while a git source still clones;
policies of that source, deny rules among them, are then missing. Such an
answer is never loaded. Before the first complete answer there are no
policies: health, `permission.v1` and the UI answer `503`, so callers fail
closed rather than decide on a partial set, with the problem "the catalog has
not read every source yet; policies are not loaded until it has". After one,
the policies last loaded stay in force, with the problem "the catalog has not
read every source again yet; keeping the policies last loaded". The next
complete answer loads as usual.

A new config push replaces the old one: the old poll loop stops and a new loader
starts. Health is `503` until the new loader has a policy snapshot.

Before the first successful policy load the UI and `/api/.../policies` answer
`503`, because `permission-rbac.policy.read` cannot be evaluated without policies.
Check the plugin log: every load problem is logged at `WARN` with its `source`,
`line` and `message` each time a reload fails.

`kigumi.yml`:

```yaml
apiVersion: kigumi/v1

plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
    config:
      extraKindSchemas: [./kigumi-plugins/permission-rbac/schemas]   # Role, RoleBinding, Policy
  # ... and the catalog sources (catalog-source-fs, catalog-source-git)
  - name: permission-rbac
    run: ./kigumi-plugins/permission-rbac/bin/permission-rbac
    trustRoot: true
    requires: [catalog.v1]
    config:
      sources:
        - files: { dir: /etc/kigumi/policies }
        - catalog: { namespaces: [kigumi-system] }
      pollInterval: 10s
      resourceGrants:
        allowedPermissions: [catalog.entity.read]
```

With a catalog source, list `requires: [catalog.v1]` for permission-rbac. Core
configures plugins one at a time in dependency order, and an optional
capability does not order anything. Without `requires`, permission-rbac may be
configured before the catalog provider; its catalog fetch then gets `503`, its
health stays `503`, and core fails to start. Until the first good load that
`503` shows as "catalog provider not available yet; if this persists at
startup, list requires: [catalog.v1] for this plugin in kigumi.yml".

## API

`POST /_kigumi/cap/permission.v1/authorize` with
`{"checks": [{"permission": "catalog.entity.read", "resource": {"type": "catalog-entity", "ref": "component:default/payments", "attributes": {...}}}]}`
(1 to 1000 checks, body at most 1 MiB; `resource` optional) returns
`{"results": [{"allow": true, "reason": "policy/catalog-access#1"}]}` in the
same order.

| Status | Code | When |
|---|---|---|
| 400 | `identity_required` | no `X-Kigumi-Identity` |
| 400 | `bad_request` | malformed body, 0 or more than 1000 checks, invalid permission name (the message names the index) |
| 401 | `invalid_identity` | bad signature, `alg` not EdDSA, wrong `iss` or `aud`, expired or no `exp` |
| 503 | `identity_unavailable` | core's keys cannot be fetched and none are cached |
| 503 | `policies_unavailable` | no policy snapshot loaded yet |

Keys are cached by `kid`; an unknown `kid` triggers a JWKS refetch at most once
per 30 s (fetch timeout 2 s). Entity kinds in `sub` and `groups` are lowercased
before matching, because policy subjects are stored with lowercased kinds.

`GET /api/permissions/policies` returns
`{"roles", "bindings", "policies", "problems", "loadedAt", "declared", "warnings"}`
(`declaredError` when core's list of declared permissions cannot be read); bindings and
rules carry `inheritDepth` when it is above 0. Both it and the UI
need the caller to be allowed `permission-rbac.policy.read` (no resource) by the
current policies, otherwise `403 forbidden`. Errors look like
`{"error": {"code": "...", "message": "..."}}`.

The API is described in [`openapi.yml`](../openapi.yml), served at
`GET /api/permissions/openapi.yml` and named in the manifest (`api.openapi`),
so the `api-docs` plugin lists it.
