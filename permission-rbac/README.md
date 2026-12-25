# permission-rbac

Access control for [kigumi](https://kigumi.sadman.xyz/kigumi): roles, role bindings and allow/deny policies, written as YAML and kept in git or in the catalog.

- **Nothing is allowed until a policy allows it,** and a deny always wins.
- **Grant access to users, groups, service accounts and plugins,** for everything or only some resources.
- **Decide on the entity itself,** such as its owner, lifecycle or labels, with [conditions](docs/conditions.md).
- **Changes apply within seconds.** A broken policy never opens anything: the last good set stays in force.

## Quick start

```yaml
plugins:
  - name: permission-rbac
    run: ./kigumi-plugins/permission-rbac/bin/permission-rbac
    trustRoot: true
    config:
      sources:
        - files: {dir: /etc/kigumi/policies}
```

Start from [`examples/policies/`](examples/policies): copy it to that directory and put your own admin group in place of `group:default/admins`. Out of the box:

- Admins can do everything.
- Everyone can open plugins, make API tokens, and see all people and groups.
- Everyone reads what their groups own, and the groups below them. They can only find the rest of the catalog: its title and owner.

For a catalog everyone can read, also load [`examples/policies-open/`](examples/policies-open). See [Open or closed catalog](docs/policies.md#open-or-closed-catalog).

The policy page at `/permissions` shows the roles, bindings and rules in force, any problems, and every permission there is.

| You want to | Read |
|---|---|
| Write policies, or see how a decision is made | [Writing policies](docs/policies.md) |
| Grant or deny by owner, environment, time and more | [Conditions](docs/conditions.md) |
| Keep policies in the catalog, or use the API | [Reference](docs/reference.md) |

## How it works

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: catalog-editor}
spec:
  permissions: [catalog.entity.read, catalog.entity.update]
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: dev-editors}
spec:
  role: catalog-editor
  subjects: [group:default/dev]
  resources: {kinds: [component]}
  when: resource.spec.lifecycle != "production"
---
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: prod-protection}
spec:
  rules:
    - effect: deny
      subjects: ["*"]
      permissions: [catalog.entity.delete]
      when: resource.?metadata.?labels[?"env"].orValue("") == "prod"
```

- A **Role** is a set of permissions. `catalog.entity.*` matches every `catalog.entity` permission.
- A **RoleBinding** gives a role to users, groups, service accounts or plugins. It can be only for some resources, or under a condition.
- A **Policy** is a list of allow and deny rules. Any matching deny wins over every allow.

```mermaid
flowchart LR
    files("Policy files") & cat("Catalog<br/><small>kigumi-system</small>") --> load("Load and validate<br/><small>a bad set is rejected,<br/>the last good one stays</small>")
    check(["Check<br/><small>user · permission · resource</small>"]) --> deny{"Any matching<br/>deny rule?"}
    load -.-> deny
    deny -- yes --> D(["Deny"])
    deny -- no --> allow{"Role binding, allow rule<br/>or entity grant?"}
    allow -- yes --> A(["Allow"])
    allow -- no --> D2(["Deny<br/><small>default</small>"])

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#2563eb2e,stroke:#2563eb,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef catalog fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef ext fill:#64748b1a,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
    linkStyle default stroke:#94a3b8,stroke-width:1.5px
    classDef allow fill:#16a34a2e,stroke:#16a34a,stroke-width:2px
    classDef deny fill:#dc26262e,stroke:#dc2626,stroke-width:2px
    class files,cat,load platform
    class check user
    class deny,allow core
    class A allow
    class D,D2 deny
```

Who can open a plugin is the permission `plugin.access` on that plugin. Each plugin's README lists the permissions it checks.

## Policies in the catalog

You can also manage policies as catalog entities:

```yaml
config:
  sources:
    - files: {dir: /etc/kigumi/policies}
    - catalog: {namespaces: [kigumi-system]}
```

> [!IMPORTANT]
> Only list namespaces that few trusted people can write to. Anyone who can create a RoleBinding there can grant themselves access.

The catalog must know these kinds, and permission-rbac must start after it. [Reference](docs/reference.md#policies-in-the-catalog) has the two settings.

## Checking policies in CI

```sh
kigumi catalog validate --strict --extra-kind-schemas permission-rbac/schemas policies/
```

This checks policy files and catalog entities against the [schemas](schemas). To get the same rules in your editor, with descriptions on hover, write them to a file:

```sh
kigumi catalog schema --extra-kind-schemas permission-rbac/schemas > catalog.schema.json
```

The schemas can't find everything. A condition that doesn't compile, or a binding to a role that doesn't exist, shows only when the plugin loads the policies.

**To catch a typo in a permission,** such as `catalog.entity.raed`, ask a running kigumi with `kigumi catalog validate --server`. It fails on a Role or Policy entity with a name that nothing declares. Such a permission grants nothing, because kigumi denies every check of it.

For policies already loaded, the same is only a warning, in the catalog or on the policy page. The plugin that declares the permission may not have started yet. Patterns with `*` aren't checked.

## Configuration

| Key | Default | Description |
|---|---|---|
| `sources` | required | Where policies come from: `files: {dir}`, and at most one `catalog: {namespaces}`. |
| `pollInterval` | `10s` | How often to check for changes. |
| `resourceGrants.allowedPermissions` | `[]` (off) | Permissions entities can [grant themselves](docs/policies.md#resource-side-grants-metadataaccess), through `metadata.access`. Keep it narrow, such as `[catalog.entity.read]`. |

See the [reference](docs/reference.md#config) for details.

## Audit events

The plugin records which policies decide, in [kigumi's audit trail](../../kigumi/docs/audit-events.md):

| Type | When |
|---|---|
| `permission-rbac.policy.load` | At start, and when the policies change. A rejected change is a failure. |

Each event has a digest of the documents, so an auditor can tell which policies decided at any time. The type starts with the plugin's name in `kigumi.yml`.

## Metrics

kigumi adds these to `/_kigumi/metrics` with `plugin="permission-rbac"`, along with [the SDK's metrics](../sdk/README.md#the-sdks-metrics).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `permission_rbac_decisions_total` | counter | `result` (`allow`, `deny`) | Permission checks answered. |
| `permission_rbac_plugin_decisions_total` | counter | `caller` (the plugin), `permission`, `result` (`allow`, `deny`) | Checks answered for a [plugin acting for no user](docs/policies.md#plugins). |
| `permission_rbac_entity_reads_total` | counter | `result` (`found`, `missing`, `error`) | [Catalog entities read](docs/reference.md#how-entities-are-read) to decide checks. |
| `permission_rbac_authorize_duration_seconds` | histogram | | How long a request takes to decide all its checks, conditions included. |
| `permission_rbac_reloads_total` | counter | `result` (`applied`, `rejected`) | Loads that found a change. `rejected` keeps the policies in force. |
| `permission_rbac_policy_objects` | gauge | `kind` (`role`, `rolebinding`, `policy`) | Policy documents in force now. |
| `permission_rbac_policy_problems` | gauge | | Problems of the last load. |
| `permission_rbac_last_reload_success_timestamp_seconds` | gauge | | When the policies in force were loaded, as Unix seconds. |

What to look for:

- **`deny` jumps after a change:** a policy took too much away. One request can hold up to 1,000 checks.
- **`deny` for a plugin that broke:** it lacks that grant.
- **Problems above 0 with a `rejected` load:** the change isn't in force.
- **Entity reads with `error`:** the request was answered `503`, so the caller denied.

## Development

```sh
make build
make test
```
