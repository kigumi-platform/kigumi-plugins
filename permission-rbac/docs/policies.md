# Writing policies

Reference for policy documents: roles, role bindings, policies, resource-side grants, how a decision is made and the CEL conditions they use.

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
apiVersion: rbac.kigumi/v1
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
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: { name: dev-editors }
spec:
  role: catalog-editor                  # must name an existing Role
  subjects: [group:default/dev, user:default/alice]   # subjects, plugins or both
  plugins: [deployments]                # optional: plugins, by name in kigumi.yml
  inheritDepth: 0                       # optional, 0 to 10; see below
  resources:                            # optional scope
    types: [catalog-entity]
    refs: [component:default/payments]
    kinds: [component, api]
    namespaces: [default]
  when: resource.spec.lifecycle != "production"       # optional CEL
```

Subjects are group, user and service account refs, completed as the
catalog completes any ref: `group:<namespace>/<name>`,
`user:<namespace>/<name>` and `serviceaccount:<namespace>/<name>` in full,
or a short form, where a ref without a kind is a group's and one without a
namespace is in `default` (`dev` is `group:default/dev`). Write users and
service accounts in full (`user:default/alice`,
`serviceaccount:default/deploy-bot`). A service account also gets what its
groups (`spec.memberOf`) are granted; owning one grants nothing. `*` is
everyone: in a grant (a RoleBinding, an `allow` rule), every person signed
in, guests included, but no service account, so a pipeline gets only what
is granted to it or its groups, never what everyone may; in a `deny` rule,
every person and service account, so a deny never misses one. `*` never
matches a plugin, in a grant or a deny: a rule is for the plugins it names
in `plugins` (see [Plugins](#plugins)), so a deny meant for people does not
stop a plugin, and one meant for plugins says so. Subjects or plugins are required: a grant to everyone says `*`. Loaded through the catalog,
a RoleBinding's subjects are relations: the binding `grantsTo` each group,
user and service account, which are `grantedBy` it.

### Group inheritance: `inheritDepth`

A group subject matches users whose identity lists that group, that is its
direct members (`memberOf`). Core keeps membership direct-only; it never adds
the parents of a user's groups. `inheritDepth` lets sub-groups inherit a
binding: a group subject also matches members of groups below it, up to that
many levels down.

```yaml
apiVersion: rbac.kigumi/v1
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

An incomplete catalog answer (catalog.v1 `complete: false`, such as while a
git source still clones) may lack groups and `childOf` relations, so it is not
used: before the first complete answer the hierarchy counts as unavailable, as
above; after one, the last complete hierarchy stays, with the problem "the
catalog has not read every source again yet; keeping the last complete group
hierarchy", until the next complete answer replaces it.

These group hierarchy problems are the only ones that do not reject a reload. permission-rbac
lists `catalog.v1` as optional; with `inheritDepth` and no catalog source, add
`requires: [catalog.v1]` too, or the first polls after startup run without the
hierarchy.

`resources` is a selector. All present fields must match (AND); values within a
field are alternatives (OR). `types` matches the resource type, `refs` the
resource ref exactly, `kinds` the kind part of the ref (case-insensitive) and
`namespaces` its namespace part. A kind is a kind ref, matched exactly:
`component` is the built-in kind only, and a kind of another group names its
group, such as `policy.rbac.kigumi`; a bare name that is not a built-in kind
is a problem, since it would match nothing. A rule or binding with a selector never matches
a check that has no resource.

### Policy

An ordered list of allow or deny rules.

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: { name: prod-protection }
spec:
  rules:
    - effect: deny                       # allow | deny
      subjects: ["*"]                    # required, as for a RoleBinding
      permissions: [catalog.entity.delete]   # patterns, at least one
      resources: { types: [catalog-entity] }  # optional, same selector
      when: resource.?metadata.?labels[?"tier"].orValue("") == "prod"
```

A rule may also have `inheritDepth`, which works as for a RoleBinding, and
`plugins`.

### Plugins

A plugin's own calls, made for no user (a cache it fills, a rule it
checks), are made as the plugin: `plugin:default/<name>`, with `<name>` its
name in kigumi.yml, or as the service account `plugins[].serviceAccount`
binds to it, which is checked as any service account. Name plugins in a
RoleBinding's or rule's `plugins`, `*` for every plugin: only those rules
apply to a plugin, allow or deny; it has no groups, and `*` in subjects
never matches it. Its policies do not apply to what a plugin does for a
person, which the person's do. The catalog, permission-rbac and the auth
plugins are the trust root: their calls are not checked.

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: { name: deployments-reads-instances }
spec:
  role: plugin-reader                   # catalog.entity.read
  plugins: [deployments]
  resources: { types: [catalog-entity], kinds: [instance, component, environment, group] }
```

A permission check names a catalog entity by ref; permission-rbac reads it
in full itself (see [Catalog entities](#catalog-entities)), so a plugin
needs no read of it to ask about it. A plugin that reads an entity in full
for its own use needs read on what the entity refers to too (its owner,
environment, system): the catalog refuses such a read rather than leave
those out. A plugin name kigumi.yml does not configure is a problem when the policy is
checked and a warning when it loads.
`permission_rbac_plugin_decisions_total` shows what each plugin was
refused. To leave plugins unscoped, as before plugin identity, load
[`examples/plugins-open/`](../examples/plugins-open).

### Catalog entities

The catalog entity a check is about, its resource (type `catalog-entity`)
or an entity in its context (anywhere in it to four levels, such as
`context.fields.TO`, as `{"ref": "kind:namespace/name"}` or the entity), is read from the
catalog by ref, in full, as the trust root: what a caller sends counts for
nothing, so no plugin shapes the facts a policy judges. Only a caller in the
trust root, such as the catalog filtering what it lists, has its entities
taken as sent. An entity the catalog has not is judged by its ref alone
(`resource` is `{}`, a context entry `{"ref": ...}`), so a rule that reads
its fields does not match. If the catalog cannot answer, the request is
answered 503 and callers deny. `permission_rbac_entity_reads_total` counts
the reads. From a caller outside the trust root, a context with something
that could pass for an entity without being swapped for the catalog's is
refused with `400 bad_context`, never judged: a value nested deeper than
four levels, `{"ref": ...}` with anything beside the ref, or an object with
`kind` and `metadata` that is not an entity with a name.

#### What a policy can trust

Entities and the resource are the catalog's. The rest of a check is what the
plugin asking says of its own action: `context.labels`, `context.trigger`,
and which entities it names. The plugin that owns a permission is where it is
enforced (the policy enforcement point; permission-rbac only decides), so a
policy cannot catch a plugin that leaves out what it is about. Write rules
that fail closed when a fact is missing, rather than allow when it is:

```yaml
# A freeze no run slips past by naming no target: one that names none is
# stopped too.
- effect: deny
  subjects: ["*"]
  permissions: [workflow.run.start]
  when: >-
    activeDuring("schedule:default/change-freeze") &&
    (!has(context.target) || context.target.?spec.?environment.orValue("") == "environment:default/prod")
```

What a plugin may make others do for a person is limited by its manifest's
`delegation` (see kigumi's plugin docs); what it may do as itself, by the
rules naming it (Plugins above).

### Resource-side grants: `metadata.access`

A resource can hand out permissions itself. If its attributes (for a catalog
entity, the whole entity, as the catalog has it) contain `metadata.access`, each entry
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

`when` is a [CEL](https://cel.dev) expression that must return a bool, the
only expression language kigumi has besides [field
templates](../../guides/expressions.md). It is
compiled when policies load; a compile error is a problem with file and line.
Evaluation is limited to a cost of 10000. A `when` that is empty or only
whitespace means no condition.

Variables:

| Name | Value |
|---|---|
| `user` | map with `sub`, `groups` (list), `guest` (bool), `plugin` (bool: a plugin acting for no user, `plugin:default/<name>`), `name`, `email` |
| `permission` | the permission being checked |
| `resource` | the resource attributes map (`{}` with no resource or no attributes) |
| `resourceType`, `resourceRef` | strings, `""` without a resource |
| `context` | facts about the action rather than the resource, `{}` without them: the keys are named by the plugin that owns the permission, in its manifest; for `workflow.run.start`, `target`, the entity a run is started for, `entities`, every entity it touches, the target among them, and `labels`, the run's labels: rules about what a run may touch, such as a freeze, read `entities`; rules about whose run it is, such as owners only, read `target`; with entity fields, `fields`, field name to its entity or list of them, such as where a promotion goes; for `workflow.wait.use`, checked when someone approves or rejects a run's approval gate, the run's `target`, `entities` and `labels` as for a start, `decision` (`approve` or `reject`) and `startedBy`, who started the run (`""` when no one did in kigumi), so `context.?startedBy.orValue("") == user.sub` keeps people from approving their own runs; for `workflows.field.use`, checked on an entity picked for a Workflow's entity field that has `requires`, `workflow`, the Workflow, `field`, the field's name, and `target`, the entity the run is for, left out when there is none. Entities here and in `resource` are the catalog's in full, not the user's view, which leaves out refs to entities they may not read |
| `now` | the time of the check, a timestamp: `now < timestamp("2027-01-31T00:00:00Z")` grants until then |
| `ownerDepth` | how far below the caller the resource's owner (`spec.owner`, a group unless it names another kind) is: `0` when the owner is the caller or one of their groups, `n` when it is a group `n` levels below one of their groups, `-1` when neither or without an owner |

Functions: CEL's standard ones, its strings extension, `ref`, `tier` and `within`,
as every kigumi expression has them, with an example each, are in
[Functions](../../guides/expressions.md#functions): `startsWith`,
`endsWith`, `contains`, `matches` (RE2), `split`, `lowerAscii` and more.
Conditions add `activeDuring` and `within`.

`ref(s, defaultKind)` normalizes an entity ref the way catalog.v1 does:
`ref("team-a", "group")` and `ref("group:team-a", "group")` give
`group:default/team-a`; a full ref gets a lowercased kind; empty input gives `""`.
Example: `ref(resource.spec.owner, "group") in user.groups`.

`activeDuring(s)` is true while the [Schedule](../../../kigumi/docs/catalog-entities.md#schedule)
`s` names is active: inside one of its intervals, periods or recurrences' occurrences, in its time zone.
`s` is a ref as `ref` reads it, with kind `schedule`: `activeDuring("change-freeze")`
reads `schedule:default/change-freeze`. A Schedule the catalog does not have,
or cannot read, is an error, and so is any Schedule while the catalog's
Schedules are unavailable; as with every error, a deny rule then denies and an
allow rule grants nothing. A Schedule named as a literal that the catalog does
not have is also a problem when the policies load. The Schedules are read only
while a condition calls `activeDuring`, on each poll, so a change to one
applies within a poll.

`within(s)` is `within(resource, s)`, as every kigumi expression has
`within(e, s)` and `within(r, s)` of an entity or a ref, such as
`within(context.target, "domain:payments")` of a run's target: true when the
resource is a catalog entity inside the entity `s` names, at any depth: what its chain of containment reaches, its `partOf`
relations (`domain`, `system`, `subdomainOf`, `subsystemOf`,
`subcomponentOf`) and `childOf` ones (a group's `parent`), followed to the
top, as a [selector's `within`](../../../kigumi/docs/catalog-entities.md#entity-selectors)
follows them. Not the entity itself. `s` must name its kind, and without a
namespace is in `default`: `within("domain:commerce")` is true for its
subdomains, their systems and subsystems, their components and
subcomponents. Ask by what holds an entity, never by listing systems: a
rule on `within("domain:payments")` holds for the next system the moment it
is put in the domain. It reads the hierarchy as it is, whoever asks, as a
policy judges by what is true: the entity's own relations from the check,
what holds those from the catalog's hierarchy (catalog.v1 listAncestors),
read only while a condition calls `within`, on each poll (unchanged answers
are not sent again), so a move higher up applies within a poll. Any other
resource is inside nothing. A ref without its kind, and any while the
hierarchy is unavailable, are errors; one named as a literal that nothing in
the catalog is inside is also a problem when the policies load, so a typo
is seen.

`tier(e)` is the tier of the entity `e`, such as `resource`, `context.target`
or each of `context.entities`: an
[Environment](../../../kigumi/docs/catalog-entities.md#environment)'s own
`tier`, else the tier of the Environment its `spec.environment` names, else
`""` for one that names none, such as a service that runs everywhere.
`tier(s)` of a string is the tier of the Environment `s` names, a ref as
`ref` reads it with kind `environment`, and `""` for `""`: for a run that
makes what is not in the catalog yet, whose labels name the environment it
goes to. Tiers
are `production`, `staging`, `testing`, `development` and `other`. Ask by
tier, never by an environment's name: `tier(resource) == "production"` holds
for `prod-eu` and `prod-jp` alike, and for the next production environment the
moment it is declared. An Environment the catalog does not have, one without
a usable tier, and any while the catalog's Environments are unavailable, are
errors; one named as a literal that the catalog does not have is also a
problem when the policies load. The Environments are read only while a
condition calls `tier`, on each poll.

```yaml
# No production workflow runs during a change freeze, except by release managers.
# A run is on production when an entity it touches is in a production
# environment, or, for a run that makes what is not in the catalog yet, when
# the environment its labels name is (a Workflow's spec.labels, such as
# environment: "{values.ENVIRONMENT}").
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: change-freeze}
spec:
  rules:
    - effect: deny
      subjects: ["*"]
      permissions: [workflow.run.start]
      when: >-
        activeDuring("kigumi-system/change-freeze")
        && (context.?entities.orValue([]).exists(e, tier(e) == "production")
            || tier(context.?labels[?"environment"].orValue("")) == "production")
        && !("group:default/release-managers" in user.groups)
```

Whoever can change a Schedule changes when such a rule applies: name
Schedules from a namespace only the policy's authors write, such as
`kigumi-system`, not a team's own. Each Schedule is also on the calendar, so
everyone sees the freeze coming.

Likewise, whoever can change an Environment's tier, or an entity's
`spec.environment`, changes what such a rule treats as production: keep
Environments where only the platform's owners write, and review a change of
`environment` as your catalog's source reviews any change.

`ownerDepth` follows the group hierarchy (`childOf` relations), as
`inheritDepth` does, so a department sees what its teams own:
`ownerDepth >= 0` is the owners and every group above them, `ownerDepth == 0`
the owners only, `ownerDepth <= 1` the owners and their parent groups. It is
worked out only when a condition reads it, and the hierarchy is fetched only
while one does. Without the hierarchy it is only ever `0` or `-1`, with a
problem saying so.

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
| `catalog.problems.read` | none | catalog plugins: every problem; without it, the problems of the entities the user may read |
| `permission-rbac.policy.read` | none | this plugin's UI and API |

Plugins also declare the permissions they check in their manifests; the UI
lists every one with the roles and policy rules that grant or deny it, and
warns about permission names in roles and rules that no plugin declares (a
typo, or a plugin that has not started yet). Patterns with `*` are not warned
about. Once permission-rbac is installed, everything is denied unless a role
or policy allows it.

## Starter policy set

[`examples/policies/`](../examples/policies/starter.yaml) is closed by
default, as an organisation of departments and teams needs:

- Members of `group:default/admins` can do everything.
- Everyone can open plugins (except this one), make API tokens, sign
  command-line tools in (`kigumi auth login`) and read the directory: User and Group entities, so they can find people and teams.
- Everyone reads what their groups own and what the groups below them own
  (`ownerDepth >= 0`): a team reads its own, a department its teams'. Group
  members read their group's NotificationPolicy; everyone reads kigumi's own
  documentation in `kigumi-system`.
- Everything else in the catalog everyone can only find
  (`catalog.entity.discover`): the catalog shows that it exists, its title and
  its owner, marked Limited, so they know who to ask.
- Owners share an entity with everyone through `metadata.access` and the
  `everyone` role, when `resourceGrants.allowedPermissions` allows it:

  ```yaml
  metadata:
    access:
      - role: everyone
        permissions: [catalog.entity.read]
  ```

  Share with one department the same way, with a role of your own bound to
  its group.
- Role, RoleBinding and Policy entities, and the admins group, are for admins
  only: others neither read nor find them.
- `viewer` reads the whole catalog; bind it to those who should, such as
  auditors or a service account that looks entities up.

### Open or closed catalog

An open catalog, where everyone reads every entity, helps people find what
exists; a closed one keeps departments' and teams' entities to themselves and
those they share with, and still lets everyone find who owns what. To open
it, load [`examples/policies-open/`](../examples/policies-open/open.yaml) as
well: it binds `viewer` to everyone. The deny rules still hide policy
entities and the admins group.

```yaml
sources:
  - files: {dir: permission-rbac/examples/policies}
  - files: {dir: permission-rbac/examples/policies-open}   # open catalog
```

For policies stored as catalog entities, see
`../catalog-source-fs/examples/catalog/kigumi-system/`; `../examples/demo` runs
both together.

Core uses `plugin.access` both to list a plugin in the nav and to let users open
it, so deny it for plugins a group should not see. `refs` must match the
plugin's `name` in `kigumi.yml`; the starter set hides this plugin from
non-admins.

The `hide-policy-entities` policy is only relevant with the catalog source: see [policies in the catalog](reference.md#catalog-source)
on who can read policy entities.

### Guests

Guest access is an auth plugin (`auth-guest`): core gives guests the identity
`user:default/guest` in `group:default/guest`, with `user.guest` true. Write
guest rules against that group (or `user.guest` in a `when`). The starter
set's grants to everyone (`subjects: ["*"]`) include guests, and a binding can
only add, so narrowing what guests see takes a deny rule. The demo does that in
`../examples/demo/policies/guests.yaml`: guests may open the home page and the
sign-in plugins, and nothing else.
