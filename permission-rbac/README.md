# permission-rbac

Pages use the kigumi shell when `ui-shell` is installed.

kigumi plugin providing `permission.v1`: roles, role bindings and allow/deny
policies with CEL conditions, loaded from YAML files. Other plugins (and core,
for `plugin.access`) ask it whether the current user may do something; it
answers batched `authorize` calls. Default is deny, a matching deny always
wins, and anything that cannot be evaluated never grants access.

Identity comes only from the core-signed `X-Kigumi-Identity` JWT (EdDSA,
`iss` `kigumi`, `aud` this plugin's name), verified against core's JWKS at
`<KIGUMI_CORE>/_kigumi/jwks`. A request body can never name the user. Resources
are described by the caller (type, ref, attributes), so the plugin needs no
catalog access to decide; only `inheritDepth` (below) reads the group hierarchy
from `catalog.v1`.

## Policy documents

YAML files (`*.yaml`, `*.yml`, recursive, multi-document) under each configured
directory. Symlinks are never followed. Every document has
`apiVersion: kigumi/v1`, `kind`, `metadata.name` (`^[a-z0-9][a-z0-9-]{0,62}$`,
unique per kind) and optional `metadata.description`. Unknown fields are
problems. If any document has a problem the whole reload is rejected and the
previous policy set stays in force; problems are listed in the UI.

### Role

A named set of permission patterns.

```yaml
apiVersion: kigumi/v1
kind: Role
metadata: { name: catalog-editor }
spec:
  permissions: [catalog.entity.read, catalog.entity.update]
```

`permissions` may be empty: such a role is a handle that resources grant to
through `metadata.access` (see below).

Permission names are dot-separated lowercase segments
(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`). Patterns use `*` as a whole segment:
a `*` segment matches exactly one segment, except a final `*`, which matches one
or more remaining segments; a pattern of only `*` matches every permission.
`catalog.entity.*` matches `catalog.entity.read`; `*.read` matches `catalog.read`
but not `catalog.entity.read`; `catalog.*` matches `catalog.entity.read`.

### RoleBinding

Grants a role to subjects, optionally scoped to resources and conditional.

```yaml
apiVersion: kigumi/v1
kind: RoleBinding
metadata: { name: dev-editors }
spec:
  role: catalog-editor                  # must name an existing Role
  subjects: [group:default/dev, user:default/alice]   # at least one
  inheritDepth: 0                       # optional, 0 to 10; see below
  resources:                            # optional scope
    types: [catalog-entity]
    refs: [component:default/payments]
    kinds: [component, api]
    namespaces: [default]
  when: resource.spec.lifecycle != "production"       # optional CEL
```

Subjects are full entity refs (`user:<namespace>/<name>`,
`group:<namespace>/<name>`; the kind is lowercased on load) or `*` for any
identity, guests included. Short forms like `alice` are problems.

### Group inheritance: `inheritDepth`

A group subject matches users whose identity lists that group, that is its
direct members (`memberOf`). Core keeps membership direct-only; it never adds
the parents of a user's groups. `inheritDepth` lets sub-groups inherit a
binding: a group subject also matches members of groups below it, up to that
many levels down.

```yaml
apiVersion: kigumi/v1
kind: RoleBinding
metadata: { name: engineering-viewers }
spec:
  role: catalog-viewer
  subjects: [group:default/engineering]
  inheritDepth: 2
```

- `0` (the default): direct members of `engineering` only.
- `1`: also members of its child groups (`spec.parent: engineering`).
- `2`: also members of its grandchildren.
- At most `10`. A negative, larger or non-integer value is a problem.

It only widens `group:` subjects; `user:` subjects and `*` are unaffected. A
group with several parents is reached through any of them, and a cycle in the
hierarchy is followed only once.

The hierarchy comes from `catalog.v1`: every Group entity of every namespace,
through its `childOf` relations (what catalog-fs computes from `spec.parent`).
It is fetched on every poll, together with the catalog source, and only while
some binding or rule has an `inheritDepth` above 0; a changed parent applies at
the next poll, swapped in with the rest of the policy set. Whoever can set a
Group's `parent` in the catalog decides who inherits, just as whoever can set
`memberOf` decides who is a direct member.

If the hierarchy is unavailable (no `catalog.v1` provider, an outage, a bad
answer) the policy set still loads, and the problem `group hierarchy
unavailable` is shown in the UI and logged. It never widens access:

- role bindings and allow rules match direct members only, as with
  `inheritDepth: 0`;
- a deny rule cannot tell who is below its groups, so its group subjects match
  every identity that is in any group, the way a deny condition that errors
  denies. Its `user:` subjects and `*` behave as usual.

This problem is the only one that does not reject a reload. permission-rbac
lists `catalog.v1` as optional; with `inheritDepth` and no catalog source, add
`requires: [catalog.v1]` too, or the first polls after startup run without the
hierarchy.

`resources` is a selector. All present fields must match (AND); values within a
field are alternatives (OR). `types` matches the resource type, `refs` the
resource ref exactly, `kinds` the kind part of the ref (case-insensitive) and
`namespaces` its namespace part. A rule or binding with a selector never matches
a check that has no resource.

### Policy

An ordered list of allow or deny rules.

```yaml
apiVersion: kigumi/v1
kind: Policy
metadata: { name: prod-protection }
spec:
  rules:
    - effect: deny                       # allow | deny
      subjects: ["*"]                    # optional; omitted = any identity
      permissions: [catalog.entity.delete]   # patterns, at least one
      resources: { types: [catalog-entity] }  # optional, same selector
      when: resource.?metadata.?labels[?"tier"].orValue("") == "prod"
```

A rule may also have `inheritDepth`, which works as for a RoleBinding.

### Resource-side grants: `metadata.access`

A resource can hand out permissions itself. If the attributes the caller sends
(for a catalog entity, the whole entity) contain `metadata.access`, each entry
of that list may grant:

```yaml
metadata:
  name: payments
  access:
    - role: owner-handle
      permissions: [catalog.entity.update]
```

An entry applies when all of these hold:

- the caller holds that role through a RoleBinding that has **no** `resources`
  selector (subjects match and its `when`, evaluated for this check, is absent
  or true);
- the entry's `permissions` (required, non-empty patterns) match the permission
  being checked;
- the permission also matches one of `resourceGrants.allowedPermissions` in the
  plugin config.

Malformed entries are ignored. The role's own `permissions` do not matter here:
use a role with empty permissions as a handle (`permissions: []`) bound to the
people who may receive grants.

### Why `resourceGrants.allowedPermissions` exists

Anyone who can edit an entity can write `metadata.access`. Without a limit, an
editor could grant themselves, or anyone holding a handle role, any permission
on that entity. `allowedPermissions` is the operator's cap: only permissions
matching one of its patterns can ever be granted from the resource side. It
defaults to `[]`, which switches resource-side grants off. Keep it narrow, for
example `[catalog.entity.read]`, and never put `*` in it unless entity editors
are fully trusted.

## Decision order

For one check:

1. **Deny pass.** Every Policy rule with `effect: deny` whose subjects,
   permissions and resource selector match: if `when` is absent, true **or
   errors**, the answer is deny (`policy/<name>#<index>`).
2. **Allow pass**, first match wins in this order. A `when` that errors counts
   as false.
   1. RoleBindings whose subjects match, whose role has a matching pattern,
      whose selector matches and whose `when` is absent or true
      (`rolebinding/<name>`).
   2. Policy rules with `effect: allow`, same matching (`policy/<name>#<index>`).
   3. Resource-side grants (`resource-access#<index>`).
3. Otherwise deny (`default-deny`).

The `reason` in each result names the deciding rule.

## Conditions (CEL)

`when` is a [CEL](https://cel.dev) expression that must return a bool. It is
compiled when policies load; a compile error is a problem with file and line.
Evaluation is limited to a cost of 10000. A `when` that is empty or only
whitespace means no condition.

Variables:

| Name | Value |
|---|---|
| `user` | map with `sub`, `groups` (list), `guest` (bool), `name`, `email` |
| `permission` | the permission being checked |
| `resource` | the resource attributes map (`{}` with no resource or no attributes) |
| `resourceType`, `resourceRef` | strings, `""` without a resource |

`ref(s, defaultKind)` normalizes an entity ref the way catalog.v1 does:
`ref("team-a", "group")` and `ref("group:team-a", "group")` give
`group:default/team-a`; a full ref gets a lowercased kind; empty input gives `""`.
Example: `ref(resource.spec.owner, "group") in user.groups`.

Optional types are enabled. Reading a field that is not there is an error, not
`null`. Write conditions that survive missing data:

```cel
has(resource.spec) && has(resource.spec.lifecycle) && resource.spec.lifecycle == "production"
resource.?metadata.?labels[?"tier"].orValue("") == "prod"
```

An erroring `when` on a **deny** rule denies; on anything that grants it
grants nothing. So a sloppy deny condition fails closed, a sloppy allow
condition fails closed too.

**Warning:** a deny rule without a `resources` scope whose `when` reads
`resource.*` denies every resource-less check for its permissions: with no
resource the attribute map is empty, the read errors, and an erroring deny
condition denies. Scope such rules (`resources: { types: [...] }`) or use the
optional-chaining forms above, which yield a value instead of an error.

## Well-known permissions

| Permission | Resource | Used by |
|---|---|---|
| `plugin.access` | type `plugin`, ref = plugin name | core, before serving a plugin |
| `catalog.entity.read` | type `catalog-entity`, ref = entity ref, attributes = the full entity | catalog plugins |
| `catalog.problems.read` | none | catalog plugins, for the problems endpoint and page |
| `permission.policy.read` | none | this plugin's UI and API |

Plugins also declare the permissions they check in their manifests; the UI
lists every one with the roles and policy rules that grant or deny it, and
warns about permission names in roles and rules that no plugin declares (a
typo, or a plugin that has not started yet). Patterns with `*` are not warned
about. Once permission-rbac is installed, everything is denied unless a role
or policy allows it.

## Starter policy set

Members of `group:default/admins` can do everything; everyone (guests included)
can open plugins and read catalog entities. The same files live in
`examples/policies/`. For policies stored as catalog entities, see
`../catalog-source-fs/examples/catalog/kigumi-system/`; `../examples/demo` runs both
together.

```yaml
apiVersion: kigumi/v1
kind: Role
metadata: { name: admin }
spec:
  permissions: ["*"]
---
apiVersion: kigumi/v1
kind: Role
metadata: { name: viewer }
spec:
  permissions: [plugin.access, catalog.entity.read]
---
apiVersion: kigumi/v1
kind: RoleBinding
metadata: { name: admins }
spec:
  role: admin
  subjects: [group:default/admins]
---
apiVersion: kigumi/v1
kind: RoleBinding
metadata: { name: everyone-views }
spec:
  role: viewer
  subjects: ["*"]
---
apiVersion: kigumi/v1
kind: Policy
metadata: { name: hide-policy-entities }
spec:
  rules:
    - effect: deny
      permissions: [catalog.entity.read]
      resources: { types: [catalog-entity], kinds: [role, rolebinding, policy] }
      when: '!("group:default/admins" in user.groups)'
---
apiVersion: kigumi/v1
kind: Policy
metadata: { name: hide-permissions-plugin }
spec:
  rules:
    - effect: deny
      permissions: [plugin.access]
      resources: { types: [plugin], refs: [permission-rbac] }
      when: '!("group:default/admins" in user.groups)'
```

Core uses `plugin.access` both to list a plugin in the nav and to let users open
it, so deny it for plugins a group should not see. `refs` must match the
plugin's `name` in `kigumi.yml`; the policy above hides this plugin from
non-admins.

The `hide-policy-entities` policy is only relevant with the catalog source: see the note under
"Catalog source" on who can read policy entities.

### Guests

Guest access is an auth plugin (`auth-guest`): core gives guests the identity
`user:default/guest` in `group:default/guest`, with `user.guest` true. Write
guest rules against that group (or `user.guest` in a `when`). The starter
set's `everyone-views` (`subjects: ["*"]`) includes guests, and a binding can
only add, so narrowing what guests see takes a deny rule. The demo does that in
`../examples/demo/policies/guests.yaml`: guests may open the home page and the
sign-in plugins, and nothing else.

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
catalog provider must load these kinds; with the catalog plugin set
`extraKinds: [Role, RoleBinding, Policy]`. An entity becomes the document with
its `kind`, `metadata.name` (and `description`) and `spec`; problems and the UI
show its source as `catalog:<entity ref>` with line `0`.

Only the listed `namespaces` are requested (kinds `role`, `rolebinding`,
`policy`, 1000 per page; namespaces are lowercase, as in catalog.v1). An entity
that comes back from another namespace or of another kind than requested is a
problem (`entity outside the configured namespaces`) and rejects the reload. So
does a listing whose total changes while paging. This restriction matters: a catalog is writable by many people, and if any
namespace counted, whoever can create a Role or RoleBinding entity anywhere
could grant themselves access. List only namespaces that few trusted people
can write to, such as `kigumi-system`.

Role, RoleBinding and Policy entities are ordinary catalog entities: under the
starter policy anyone with `catalog.entity.read` can read them, which shows who
holds which role. Restrict them to admins with a deny rule like the one in the
starter set (`kinds: [role, rolebinding, policy]`, `when` the user is not in your
admin group).

The plugin reads the catalog as a system call (no user identity), so catalog
read permissions do not hide these entities from it. If core answers
`404 capability_not_found`, the reload is rejected and the active policies stay
in force, with the problem "catalog source configured but no catalog.v1
provider". If the catalog is unavailable (`503`, timeout, other errors) the
active policies stay in force and the problem is shown. Until a first full load
succeeds, health is `503`.

A new config push replaces the old one: the old poll loop stops and a new loader
starts. Health is `503` until the new loader has a policy snapshot.

Before the first successful policy load the UI and `/api/.../policies` answer
`503`, because `permission.policy.read` cannot be evaluated without policies.
Check the plugin log: every load problem is logged at `WARN` with its `source`,
`line` and `message` each time a reload fails.

`kigumi.yml`:

```yaml
apiVersion: kigumi/v1

plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    config:
      extraKinds: [Role, RoleBinding, Policy]
  # ... and the catalog sources (catalog-source-fs, catalog-source-git)
  - name: permission-rbac
    run: ./kigumi-plugins/permission-rbac/bin/permission-rbac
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
`{"results": [{"allow": true, "reason": "rolebinding/everyone-views"}]}` in the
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
need the caller to be allowed `permission.policy.read` (no resource) by the
current policies, otherwise `403 forbidden`. Errors look like
`{"error": {"code": "...", "message": "..."}}`.

The API is described in [`openapi.yml`](openapi.yml), served at
`GET /api/permissions/openapi.yml` and named in the manifest (`api.openapi`),
so the `api-docs` plugin lists it.

## UI

Server-rendered HTML with no JavaScript at `/permissions/` (links are built from
`X-Forwarded-Prefix`): current problems, warnings, the permissions plugins declare, roles, role bindings, policy rules and
when policies were last loaded. A binding or rule with an `inheritDepth` shows
it under its subjects, as "inherited 2 levels down".

## Build and test

```sh
make build   # bin/permission-rbac
make test    # go vet and go test
```

Environment (set by core for managed plugins): `KIGUMI_TOKEN`, `KIGUMI_CORE`
(core's local URL, used for JWKS), `KIGUMI_PLUGIN_NAME`, `KIGUMI_LISTEN`,
`KIGUMI_CONFIG`.

Dependencies: Go standard library, `gopkg.in/yaml.v3`, `cel.dev/cel-go` and
`github.com/golang-jwt/jwt/v5`.
