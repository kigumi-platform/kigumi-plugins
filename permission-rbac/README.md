# permission-rbac

Access control for [kigumi](https://kigumi.sadman.xyz/kigumi): roles, role bindings and allow/deny policies, written as YAML and kept in git or in the catalog.

## Features

- **Default deny:** nothing is allowed until a role or policy allows it.
- **Roles and bindings** for users, groups and service accounts, with optional scope to kinds, namespaces or single entities.
- **Deny policies** that always win, for guardrails like "nobody deletes production".
- **Conditions in [CEL](https://cel.dev):** decide on the entity itself, such as its owner, lifecycle or labels.
- **Group inheritance:** let sub-teams inherit a parent team's access.
- **Owner-granted access:** entities can share access themselves, within limits you set.
- **Fails closed:** a broken policy file never opens anything. The last good set stays in force.
- **In force or not, on each entity's page:** each Role, RoleBinding and Policy entity shows its `Ready` condition (`entity-status.v1`): `InForce`, `Invalid` with its own problem, or `Held` when another document's problem keeps the whole change out, as the plugin loads all documents or none.
- **Policy page** at `/permissions`: roles, bindings, rules, problems, and every permission core, the contracts and plugins declare.
- Changes apply within seconds, no restart.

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

Start from [`examples/policies/`](examples/policies), closed by default: admins can do everything; everyone can open plugins, make API tokens, sign command-line tools in and read the directory, reads what their groups and the groups below them own, and can only find the rest of the catalog (its title and owner). Load [`examples/policies-open/`](examples/policies-open) as well for an open catalog. See [Open or closed catalog](docs/policies.md#open-or-closed-catalog).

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
- A **RoleBinding** gives a role to users, groups and service accounts, optionally only for some resources or under a condition.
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

Who may see a plugin at all is the `plugin.access` permission on that plugin. Each plugin's README lists the permissions it checks.

See [Writing policies](docs/policies.md) for the full syntax, decision order, CEL conditions and the starter set.

## Policies in the catalog

Policies can also live in the catalog as entities, managed like everything else:

```yaml
config:
  sources:
    - files: {dir: /etc/kigumi/policies}
    - catalog: {namespaces: [kigumi-system]}
```

The catalog must load the policy kinds, `Role`, `RoleBinding` and `Policy` in the group `rbac.kigumi` (`apiVersion: rbac.kigumi/v1`): `extraKindSchemas: [<this plugin>/schemas]`. Their refs carry the group, such as `rolebinding.rbac.kigumi:kigumi-system/b`, and so does a resource selector that names them: `kinds: [policy.rbac.kigumi]`. And permission-rbac needs `requires: [catalog.v1]` in `kigumi.yml`.

While the catalog has not read every source (catalog.v1 `complete: false`, such as while a git source clones after a restart), its answer is never loaded: the policies last loaded stay in force, and before the first complete answer there are none, so health and `permission.v1` answer `503` and callers fail closed. See [reference](docs/reference.md#catalog-source).

> [!IMPORTANT]
> Only list namespaces that few trusted people can write to. Anyone who can create a RoleBinding there can grant themselves access.

### Checking policy files

[`schemas/`](schemas) holds the JSON Schemas of the `spec` of `Role`, `RoleBinding` and `Policy`, kept to what this plugin loads (a test checks both ways). Check policy files in CI, as files or as catalog entities, with:

```sh
kigumi catalog validate --strict --extra-kind-schemas permission-rbac/schemas policies/
```

`kigumi catalog schema --extra-kind-schemas permission-rbac/schemas > catalog.schema.json` gives editors the same rules, with descriptions on hover. The schemas cannot check all the plugin does: a CEL `when` that does not compile, or a binding to a role that does not exist, shows only when the plugin loads the files.

A permission no one declares (core, a contract or a plugin's manifest; the policy page lists them) grants nothing, since core denies every check of it. So the plugin validates its `Role` and `Policy` entities (`entity-validator.v1`): `kigumi catalog validate --server` fails on a proposed one that names an undeclared permission, a typo such as `catalog.entity.raed`, and the catalog shows a warning on a loaded one, which may name a permission of a plugin that has not started yet. Patterns with `*` are not checked. Policy files show the same as warnings on the policy page.

A role that grants a permission grants what it implies too (`implies` in its declaration, such as `notifications.admin.silences.manage` implying `.read`), as core lists them. A deny names the permission itself: denying `manage` leaves `read` to the role.

## Configuration

| Key | Default | Description |
|---|---|---|
| `sources` | required | Where policies come from: `files: {dir}` and at most one `catalog: {namespaces}` |
| `pollInterval` | `10s` | How often to check for changes |
| `resourceGrants.allowedPermissions` | `[]` (off) | Permissions entities may grant through `metadata.access`. Keep it narrow, such as `[catalog.entity.read]` |

See the [reference](docs/reference.md) for details, timing and the API.

## Audit events

The plugin records which policies decide in core's audit trail (see core's `docs/audit-events.md`):

| Type | When |
|---|---|
| `permission-rbac.policy.load` | At start, and when the policy files or Policy entities change. A rejected change is a failure, and the last good set stays in force |

Each event carries the documents' digest, so an auditor can tell which set decided at any time. The type is named after the plugin.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="permission-rbac"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `permission_rbac_decisions_total` | counter | `result` (`allow`, `deny`) | Permission checks answered; one authorize request holds up to 1,000. A jump in `deny` after a change is a policy that took too much away |
| `permission_rbac_plugin_decisions_total` | counter | `caller` (the plugin), `permission`, `result` (`allow`, `deny`) | Checks answered for a plugin acting for no user (`plugin:default/<name>`), so moving to scoped plugins shows what each needs: a `deny` that broke a plugin is a grant it lacks. Core checks only declared permissions, so the labels stay few |
| `permission_rbac_entity_reads_total` | counter | `result` (`found`, `missing`, `error`) | Catalog entities read for checks from callers outside the trust root: the provider reads the entity a check is about itself, in full, rather than take the caller's word. `missing` is judged by its ref alone; an `error` answers the request 503 |
| `permission_rbac_authorize_duration_seconds` | histogram | | How long an authorize request takes to decide all its checks, conditions included |
| `permission_rbac_reloads_total` | counter | `result` (`applied`, `rejected`) | Reloads that found a change in the files or the catalog; `rejected` keeps the set in force before |
| `permission_rbac_policy_objects` | gauge | `kind` (`role`, `rolebinding`, `policy`) | Policy objects in force now |
| `permission_rbac_policy_problems` | gauge | | Problems of the last reload; above 0 with a `rejected` reload, the change is not in force |
| `permission_rbac_last_reload_success_timestamp_seconds` | gauge | | When the set in force was loaded, as Unix seconds |

## Development

```sh
make build
make test
```
