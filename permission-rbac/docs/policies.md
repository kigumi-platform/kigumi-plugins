# Writing policies

Policies are YAML documents of three kinds. Nothing is allowed until one of them allows it.

| You want to | Write a |
|---|---|
| Name a set of permissions | [Role](#role) |
| Give a role to people, groups, service accounts or plugins | [RoleBinding](#rolebinding) |
| Allow or deny something directly, above all to deny | [Policy](#policy) |

To start, copy the [starter set](#starter-policy-set) and change it.

## Policy documents

Every document looks like this:

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata:
  name: catalog-editor
  description: Edits the catalog   # optional
spec: {}
```

- **Files:** the plugin reads every `*.yaml` and `*.yml` file under each directory you configure. A file can hold several documents. Symlinks inside a directory are skipped.
- **Names** are unique per kind, across all your files. They have at most 63 lowercase letters, digits and `-`, and start with a letter or digit.
- **One problem holds back everything.** If any document has a problem, such as an unknown field, nothing changes and the last good policies stay in force. The policy page lists the problems.

### Role

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata: { name: catalog-editor }
spec:
  permissions: [catalog.entity.read, catalog.entity.update]
```

You can use `*` for a whole part of a permission's name. At the end it matches one or more parts, elsewhere exactly one:

| Pattern | Matches | Doesn't match |
|---|---|---|
| `*` | Every permission | |
| `catalog.*` | `catalog.entity.read` | |
| `catalog.entity.*` | `catalog.entity.read` | `catalog.problems.read` |
| `*.read` | `catalog.read` | `catalog.entity.read` |

A role grants what its permissions imply too. For example, `notifications.admin.silences.manage` implies `.read`.

`permissions` can be empty. Such a role is a handle that [entities share access through](#resource-side-grants-metadataaccess).

### RoleBinding

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: { name: dev-editors }
spec:
  role: catalog-editor
  subjects: [group:default/dev, user:default/alice]
  resources: { kinds: [component] }
  when: resource.spec.lifecycle != "production"
```

| Field | Meaning |
|---|---|
| `role` | The role to give. It must exist. |
| `subjects` | [Who gets it](#subjects). |
| `plugins` | [Plugins](#plugins) that get it, by name. |
| `inheritDepth` | [Include groups below](#group-inheritance-inheritdepth), 0 to 10 levels. Default 0. |
| `resources` | [Only for these resources](#resources). |
| `when` | [Only when this is true](conditions.md). |

`role` is required, and `subjects` or `plugins`.

### Policy

A Policy is a list of rules that allow or deny:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: { name: prod-protection }
spec:
  rules:
    - effect: deny                       # allow | deny
      subjects: ["*"]
      permissions: [catalog.entity.delete]
      resources: { types: [catalog-entity] }
      when: resource.?metadata.?labels[?"tier"].orValue("") == "prod"
```

A rule takes the same `subjects`, `plugins`, `inheritDepth`, `resources` and `when` as a RoleBinding. It needs at least one permission, and patterns work as in a Role.

A deny covers only the permission it names. Denying `manage` leaves a permission it implies, such as `read`, to the roles that grant it.

## How the kinds connect

An arrow goes from the entity that has the field to the one it names. In the catalog, both entities show it as a relation.

<!-- kinds: Made from the schemas by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this part. -->

```mermaid
flowchart TB
    rolebinding_rbac_kigumi("<b>RoleBinding</b>"):::plugin
    group("<b>Group</b>"):::core
    user("<b>User</b>"):::user
    serviceaccount("<b>ServiceAccount</b>"):::signin

    rolebinding_rbac_kigumi -- "grantsTo" --> group
    rolebinding_rbac_kigumi -- "grantsTo" --> user
    rolebinding_rbac_kigumi -- "grantsTo" --> serviceaccount

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef signin fill:#db27771f,stroke:#db2777,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

<!-- /kinds -->

A RoleBinding's `role` and a Policy's `subjects` are names the plugin checks itself, so they make no relation in the catalog.

## Subjects

| Subject | Matches |
|---|---|
| `group:default/dev` | People and service accounts directly in the group. |
| `user:default/alice` | One person. |
| `serviceaccount:default/deploy-bot` | One service account. |
| `*` | Everyone, but see below. |

A name alone is a group: `dev` is `group:default/dev`. Without a namespace, a ref is in `default`. Write users and service accounts in full.

A service account also gets what its groups (`spec.memberOf`) are granted. Owning one grants nothing.

**`*` means more in a deny than in a grant:**

| | People, guests included | Service accounts | Plugins |
|---|---|---|---|
| `*` in a RoleBinding or an allow rule | Yes | No | No |
| `*` in a deny rule | Yes | Yes | No |

So a pipeline gets only what is granted to it or its groups, and a deny never misses one. Neither is for plugins: name those in [`plugins`](#plugins).

There is no default. To grant something to everyone, write `*`.

In the catalog, a RoleBinding is related to its subjects: it `grantsTo` each of them, and they are `grantedBy` it.

### Group inheritance: `inheritDepth`

A group matches only its direct members. With `inheritDepth`, it also matches members of the groups below it:

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: { name: engineering-viewers }
spec:
  role: catalog-viewer
  subjects: [group:default/engineering]
  inheritDepth: 2
```

| `inheritDepth` | Who matches |
|---|---|
| `0` (default) | Direct members of `engineering`. |
| `1` | Also members of its child groups (`spec.parent: engineering`). |
| `2` | Also members of their child groups. |

- The most is 10.
- It changes only group subjects, not users or `*`.
- A group with several parents is reached through any of them.

**Whoever can set a Group's `parent` decides who inherits,** just as whoever sets `memberOf` decides who is a member.

The hierarchy comes from the catalog, at every poll. Add `requires: [catalog.v1]` to permission-rbac in `kigumi.yml`, or the first polls after a start run without it.

**If the hierarchy can't be read,** access never gets wider. The policy page shows `group hierarchy unavailable`, and:

- Role bindings and allow rules match direct members only.
- A deny rule with `inheritDepth` that names a group matches everyone who is in any group, because it can't tell who is below.

The [reference](reference.md#when-the-catalog-is-incomplete) covers a catalog that is still loading.

## Resources

`resources` limits a RoleBinding or rule to some resources:

```yaml
resources:
  types: [catalog-entity]
  kinds: [component, api]
  namespaces: [default]
```

| Field | Matches |
|---|---|
| `types` | The resource's type. |
| `refs` | Its ref, exactly, such as `component:default/payments`. |
| `kinds` | The kind in its ref, in any case. |
| `namespaces` | The namespace in its ref. |

Every field you give must match, with any of its values.

**A kind outside kigumi's own needs its group,** such as `policy.rbac.kigumi`. A bare name kigumi doesn't have is a problem, since it would match nothing.

With `resources`, a rule never matches a check that is about no resource.

## Plugins

Plugins make calls of their own, such as to fill a cache. No user is behind them. Give a plugin what it needs with `plugins`:

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: { name: deployments-reads-instances }
spec:
  role: plugin-reader                   # catalog.entity.read
  plugins: [deployments]
  resources: { types: [catalog-entity], kinds: [instance, component, environment, group] }
```

Use the plugin's name in `kigumi.yml`, or `*` for every plugin. In a condition, its `user.sub` is `plugin:default/<name>`.

- **Only rules that name a plugin apply to it,** to allow or to deny. It has no groups, and `*` in `subjects` never matches it. So a deny meant for people doesn't stop a plugin.
- **These rules don't apply to what a plugin does for a person.** The person's do.
- **A plugin bound to a service account** (`plugins[].serviceAccount`) is checked as that account instead.
- **The trust root isn't checked:** the catalog, permission-rbac and the sign-in plugins.

**Grant read on what an entity refers to as well.** A plugin that reads an entity in full also needs to read its owner, environment and system. The catalog refuses the read otherwise. To only ask whether something is allowed on an entity, a plugin needs no read of it.

A name that `kigumi.yml` doesn't have is a warning when the policy loads, and an error when you check it with `kigumi catalog validate --server`.

**To find out what a plugin needs,** load [`examples/plugins-open/`](../examples/plugins-open), which lets every plugin do anything. Watch `permission_rbac_plugin_decisions_total`, grant each plugin what it uses, then remove it.

## Resource-side grants: `metadata.access`

An entity's owners can share it themselves, within a limit you set:

```yaml
metadata:
  name: payments
  access:
    - role: everyone
      permissions: [catalog.entity.read]
```

This works when all of these hold:

- The person has that role through a RoleBinding without `resources`, whose `when` is true or absent.
- The permission is in the entry's `permissions`.
- The permission is also in `resourceGrants.allowedPermissions` in the plugin's config.

The role's own permissions don't matter here. Use one with `permissions: []`, bound to the people who can receive access. The starter set has `everyone`. To share with one department, bind a role of your own to its group.

Entries that aren't written correctly are ignored.

### Why `resourceGrants.allowedPermissions` exists

Anyone who can edit an entity can write `metadata.access`. Without a limit, they could grant themselves any permission on it.

So only permissions in `allowedPermissions` can be granted this way. It is empty by default, which turns these grants off. Keep it narrow, such as `[catalog.entity.read]`. Never put `*` in it unless you fully trust everyone who edits entities.

## Decision order

For each check, the first match decides:

1. **A deny rule** that matches. It denies if its `when` is true, absent, **or fails**.
2. **A RoleBinding** that matches, with a role that has the permission.
3. **An allow rule** that matches.
4. **A grant in `metadata.access`.**
5. **Otherwise, deny.**

In 2 to 4, a `when` that fails counts as false.

The answer's `reason` names what decided:

| `reason` | Decided by |
|---|---|
| `policy/<name>#<index>` | A rule of a Policy, counted from 0. |
| `rolebinding/<name>` | A RoleBinding. |
| `resource-access#<index>` | An entry of the entity's `metadata.access`. |
| `default-deny` | Nothing matched. |

## Conditions (CEL)

`when` can read the resource, the user, the time and more. [Conditions](conditions.md) lists the variables and functions, with a change freeze as an example.

## Well-known permissions

| Permission | Resource | Lets you |
|---|---|---|
| `plugin.access` | Type `plugin`, ref the plugin's name | See a plugin in the navigation and open it. |
| `catalog.entity.read` | Type `catalog-entity`, ref the entity's | Read an entity. |
| `catalog.entity.discover` | The same | Only find it: its title and owner. |
| `catalog.problems.read` | None | See every catalog problem. Without it, you see those of entities you can read. |
| `permission-rbac.policy.read` | None | See the policy page and its API. |

The policy page lists every permission, with the roles and rules that grant or deny it. It warns about names no plugin declares: a typo, or a plugin that hasn't started yet. Patterns with `*` aren't checked.

Deny `plugin.access` for plugins a group shouldn't see. In `refs`, use the plugin's name in `kigumi.yml`.

## Starter policy set

[`examples/policies/`](../examples/policies/starter.yaml) suits an organisation of departments and teams. It is closed by default.

| Who | Can |
|---|---|
| Members of `group:default/admins` | Do everything. |
| Everyone | Open plugins, except this one. |
| Everyone | Make API tokens and sign command-line tools in (`kigumi auth login`). Guests can't. |
| Everyone | Read all users and groups, except the admins group. |
| Everyone | Read what their groups own, and what the groups below them own. |
| Everyone | Read kigumi's own documentation in `kigumi-system`. |
| Everyone | Only find the rest of the catalog: title and owner, marked **Limited**. |
| Members of a group | Read its NotificationPolicy, make silences for it, and see what was sent to it. |

- Only admins can read or find the admins group and Role, RoleBinding and Policy entities. The latter matters only if you keep [policies in the catalog](reference.md#policies-in-the-catalog).
- Owners can share an entity with everyone through [`metadata.access`](#resource-side-grants-metadataaccess) and the role `everyone`.
- The role `viewer` reads the whole catalog. Bind it to those who need that, such as auditors or a service account that looks entities up.

For the same kind of policies as catalog entities, see `catalog-source-fs/examples/catalog/kigumi-system/`. The [demo](../../examples/demo) uses files and entities together.

### Open or closed catalog

- **Closed:** each team's entities are for the team, the groups above it and those it shares with. Everyone can still find who owns what.
- **Open:** everyone reads every entity, so it is easy to see what exists.

To open it, load [`examples/policies-open/`](../examples/policies-open/open.yaml) as well. It binds `viewer` to everyone. Policy entities and the admins group stay hidden.

```yaml
sources:
  - files: {dir: permission-rbac/examples/policies}
  - files: {dir: permission-rbac/examples/policies-open}   # open catalog
```

### Guests

With [auth-guest](../../auth-guest/README.md), guests are `user:default/guest` in `group:default/guest`. Write rules for that group, or read `user.guest` in a condition.

**What the starter set grants to everyone, guests get too.** Grants only add, so to give guests less, write a deny rule. The demo's `examples/demo/policies/guests.yaml` leaves them the home page, the sign-in pages, and kigumi's own documentation and API docs.
