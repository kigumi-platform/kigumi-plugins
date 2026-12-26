# permission-rbac reference

Configuration in detail, how fast changes apply, policies kept in the catalog, and the API. To write policies, read [Writing policies](policies.md).

## Config

```yaml
plugins:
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

- **`sources`:** at least one. You can list several directories, and one catalog. They feed one set of policies, so names must be unique across them.
- **`files.dir`:** a relative path starts at the plugin's working directory.
- **`pollInterval`:** at least `1s`.
- **`resourceGrants.allowedPermissions`:** the most that [`metadata.access`](policies.md#resource-side-grants-metadataaccess) can grant.

### When changes apply

You don't need to restart anything. The plugin looks for changes every `pollInterval`: a file's path, size or time, and the documents in the catalog.

| A change to | Applies within |
|---|---|
| A policy file | `pollInterval`, 10 seconds by default. |
| A policy in the catalog | The same, plus the catalog's own `refresh`, 10 seconds by default. |
| Who has `plugin.access` | 10 seconds more, because kigumi remembers those answers. |

A new plugin config starts over: the plugin answers `503` until it has loaded policies again.

## Policies in the catalog

The catalog source reads Role, RoleBinding and Policy entities. It needs two settings in `kigumi.yml`:

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
    config:
      extraKindSchemas: [./kigumi-plugins/permission-rbac/schemas]   # Role, RoleBinding, Policy
  - name: permission-rbac
    run: ./kigumi-plugins/permission-rbac/bin/permission-rbac
    trustRoot: true
    requires: [catalog.v1]                                           # start after the catalog
    config:
      sources:
        - catalog: { namespaces: [kigumi-system] }
```

**Don't leave out `requires`.** Without it, permission-rbac may start before the catalog. It then stays unhealthy and kigumi doesn't start.

These kinds are in the group `rbac.kigumi`, so refs carry it: `rolebinding.rbac.kigumi:kigumi-system/admins`. A selector needs it too: `kinds: [policy.rbac.kigumi]`.

### Catalog source

**List only namespaces that few trusted people can write to,** such as `kigumi-system`. Whoever can create a RoleBinding in one of them can grant themselves access. Entities of any other namespace are never used.

**Decide who can read these entities.** They show who holds which role, and anyone with `catalog.entity.read` on them can see that. The starter set hides them from everyone but admins. The plugin itself always sees them.

On the policy page, a problem in an entity names it as `catalog:<entity ref>`, with line `0`. An entity of the wrong kind, or one listed twice, is a problem too.

### When the catalog is incomplete

The catalog can answer before it has read every source, such as while a git repository still clones after a restart. Policies could then be missing, deny rules among them. So the plugin never loads such an answer:

| The plugin | What happens |
|---|---|
| Has loaded policies before | They stay in force. |
| Hasn't yet | It answers `503`, and callers deny everything. |

The next complete answer loads as usual. The [group hierarchy](policies.md#group-inheritance-inheritdepth) works the same way: the last complete one stays. Before the first, it counts as unavailable.

### When the catalog is down

If the catalog can't be read, or there is none, the policies in force stay. The policy page shows the problem. Until the first load, the plugin answers `503`.

A check about a catalog entity needs that entity, so it gets `503` too, and the caller denies it. Other checks are answered as usual.

## When policies don't load

One problem in any document rejects the whole change, and the last good policies stay in force.

- **The policy page** lists the problems. Before the first load it answers `503`, since only the policies can tell who may see it.
- **The log** has a `WARN` line for each problem, with its `source`, `line` and `message`.
- **An entity's page** shows whether it is in force, as its `Ready` condition:

| Reason | Meaning |
|---|---|
| `InForce` | It applies. |
| `Invalid` | It has a problem of its own. |
| `Held` | It is fine, but another document's problem holds everything back. |

Two kinds of problems don't reject a change. Conditions and rules that need the missing thing then [deny, or grant nothing](conditions.md#if-a-condition-fails):

- The group hierarchy can't be read.
- A Schedule, an Environment or what an entity is inside can't be read, or a condition names one that isn't there.

## How entities are read

A check names catalog entities by ref: its resource, and those in its context. The plugin reads each from the catalog itself, in full, so no caller decides what a policy sees.

- **Callers in the trust root** are the exception: kigumi, the catalog, this plugin and the sign-in plugins. The entities they send are used as sent. For example, the catalog does this to filter what it lists.
- **An entity that isn't in the catalog** is judged by its ref alone. `resource` is then empty, and one in the context is only `{"ref": ...}`.
- **If the catalog can't answer,** neither does the plugin: `503`, and callers deny.

An entity in the context is written `{"ref": "kind:namespace/name"}`, or as the whole entity, up to four levels deep. The plugin refuses with `400 bad_context` what could pass for an entity without being read from the catalog:

- a value nested deeper than four levels
- `{"ref": ...}` with anything beside it
- something with `kind` and `metadata` but no name

`permission_rbac_entity_reads_total` counts the reads.

## API

### Check permissions

Plugins ask through kigumi, for the user in `X-Kigumi-Identity`:

```http
POST /_kigumi/cap/permission.v1/authorize

{"checks": [{"permission": "catalog.entity.read",
             "resource": {"type": "catalog-entity", "ref": "component:default/payments"},
             "context": {}}]}
```

```json
{"results": [{"allow": true, "reason": "policy/catalog-access#1"}]}
```

Results are in the order of the checks. Send 1 to 1000 checks and at most 1 MiB. `resource` and `context` are optional. See [`permission.v1`](../../../kigumi/spec/capabilities/permission.v1/openapi.yml).

| Status | Code | When |
|---|---|---|
| 400 | `identity_required` | There is no `X-Kigumi-Identity`. |
| 400 | `bad_request` | The body is malformed, has too few or too many checks, or a wrong permission name. |
| 400 | `bad_context` | The context holds [something like an entity](#how-entities-are-read) that isn't one. |
| 401 | `invalid_identity` | The identity has a bad signature, issuer or audience, or has expired. |
| 503 | `identity_unavailable` | kigumi's keys can't be fetched, and none are cached. |
| 503 | `policies_unavailable` | No policies are loaded yet. |
| 503 | `catalog_unavailable` | The entities the checks are about can't be read. |

The plugin caches kigumi's keys. An unknown key makes it fetch them again, at most every 30 seconds.

### Read the policies

`GET /api/permissions/policies` answers what is in force:

| Field | Holds |
|---|---|
| `roles`, `bindings`, `policies` | The documents. |
| `problems` | Those of the last load. |
| `loadedAt` | When these policies were loaded. |
| `declared` | Every permission kigumi, the contracts and plugins declare. `declaredError` when that list can't be read. |
| `warnings` | Names in roles and rules that nothing declares. |

You need `permission-rbac.policy.read`, or the answer is `403 forbidden`.

[`openapi.yml`](../openapi.yml) describes this API. It is served at `/api/permissions/openapi.yml`, and the `api-docs` plugin lists it.
