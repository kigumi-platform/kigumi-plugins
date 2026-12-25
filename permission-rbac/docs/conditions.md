# Conditions

A RoleBinding or a policy rule can have a condition, `when`. It then applies only while the condition is true:

```yaml
when: resource.?spec.?lifecycle.orValue("") == "production"
```

Conditions are written in [CEL](https://cel.dev). They are compiled when the policies load, and one that doesn't compile is a problem with its file and line. An empty `when` means no condition.

## If a condition fails

A condition fails when it reads a field that isn't there, for example. What then happens depends on the rule:

| The condition of | Fails | So |
|---|---|---|
| A deny rule | The rule denies. | Access stays closed. |
| An allow rule or a RoleBinding | It grants nothing. | Access stays closed. |

Reading a missing field is an error, not `null`. Write conditions that work without it, in either of these ways:

```cel
has(resource.spec) && has(resource.spec.lifecycle) && resource.spec.lifecycle == "production"
resource.?metadata.?labels[?"tier"].orValue("") == "prod"
```

> [!WARNING]
> Some checks are about no resource, and `resource` is then empty. A deny rule that reads `resource.*` fails on them, and so denies them all. Give such a rule a `resources` selector, or use the `.?` form above.

A condition can also run out of budget, a cost of 10000. That counts as a failure too.

## Variables

| Name | Value |
|---|---|
| `user` | Who asks: a map with `sub`, `groups`, `guest`, `plugin`, `name` and `email`. |
| `permission` | The permission being checked. |
| `resource` | The [resource](#what-a-condition-can-trust), such as the whole catalog entity. Empty without one. |
| `resourceType`, `resourceRef` | The resource's type and ref. `""` without one. |
| `context` | [Facts about the action](#context), such as what a workflow run touches. Empty without any. |
| `now` | The time of the check. |
| `ownerDepth` | [How far below the user](#who-owns-it-ownerdepth) the resource's owner is. |

About `user`: `groups` is a list of full refs. `guest` and `plugin` are true or false. `plugin` is true for a [plugin acting for no user](policies.md#plugins).

To grant something until a date:

```cel
now < timestamp("2027-01-31T00:00:00Z")
```

## Context

The plugin that owns a permission names its context in its manifest. These have one:

**Starting a run, `workflow.run.start`:**

| Key | Value |
|---|---|
| `context.target` | The entity the run is for. |
| `context.entities` | Every entity the run touches, the target among them. |
| `context.labels` | The run's labels. |
| `context.fields` | For a form with entity fields: each field's name with its entity, or a list of them. |

Read `entities` for rules about what a run may touch, such as a freeze. Read `target` for rules about whose run it is, such as owners only.

**Approving or rejecting a run, `workflow.wait.use`:** `target`, `entities` and `labels` as above, and:

| Key | Value |
|---|---|
| `context.decision` | `approve` or `reject`. |
| `context.startedBy` | Who started the run. `""` when nobody did in kigumi. |

To keep people from approving their own runs, deny when this is true:

```cel
context.?startedBy.orValue("") == user.sub
```

**Picking an entity in a form, `workflows.field.use`:** for a Workflow's entity field that has `requires`.

| Key | Value |
|---|---|
| `context.workflow` | The Workflow. |
| `context.field` | The field's name. |
| `context.target` | The entity the run is for. Left out when there is none. |

## Who owns it: `ownerDepth`

`ownerDepth` compares the resource's `spec.owner` with the user. An owner without a kind is a group.

| Value | The owner is |
|---|---|
| `0` | The user, or one of their groups. |
| `1`, `2`, … | A group that many levels below one of their groups. |
| `-1` | Anyone else, or there is no owner. |

So a department can see what its teams own:

| Condition | True for |
|---|---|
| `ownerDepth == 0` | The owners only. |
| `ownerDepth <= 1 && ownerDepth >= 0` | The owners and their parent groups. |
| `ownerDepth >= 0` | The owners and every group above them. |

> [!WARNING]
> `ownerDepth <= 1` alone is also true for `-1`, which is everyone. Always add `ownerDepth >= 0`.

It follows the group hierarchy of the catalog, as [`inheritDepth`](policies.md#group-inheritance-inheritdepth) does. Without the hierarchy it is only ever `0` or `-1`, and the policy page shows a problem.

## Functions

Every kigumi expression has the functions in [Functions](../../guides/expressions.md#functions), each with an example. They include CEL's own, such as `startsWith`, `contains`, `matches` and `split`, and kigumi's `ref`, `tier` and `within`. Conditions add `activeDuring`, and `within` with one argument.

A function that asks about something in the catalog fails when it isn't there, or while the catalog can't be read. The condition then [fails](#if-a-condition-fails). If you write the name out in the condition, the policy page also shows a problem.

kigumi reads what these functions need only while a condition uses them, at each poll. So a change in the catalog applies within a poll.

### Compare refs: `ref(s, defaultKind)`

Completes an entity ref as the catalog does. `ref("team-a", "group")` and `ref("group:team-a", "group")` both give `group:default/team-a`. The kind becomes lowercase. An empty ref gives `""`.

```cel
ref(resource.spec.owner, "group") in user.groups
```

### During a schedule: `activeDuring(s)`

True while a [Schedule](../../../kigumi/docs/catalog-entities.md#schedule) is active, in its own time zone. `activeDuring("change-freeze")` reads `schedule:default/change-freeze`.

**Use a Schedule only the policy's authors can change,** such as one in `kigumi-system`. Whoever changes it changes when your rule applies. Schedules are on the calendar, so everyone sees a freeze coming.

### By environment: `tier(e)`

The tier of an entity, such as `resource`, `context.target` or one of `context.entities`. Tiers are `production`, `staging`, `testing`, `development` and `other`.

```cel
tier(resource) == "production"
```

It comes from the entity's own `tier` if it is an [Environment](../../../kigumi/docs/catalog-entities.md#environment), else from the Environment its `spec.environment` names. It is `""` for an entity that names none, such as a service that runs everywhere.

You can also give it the name of an Environment, as in `tier("prod-eu")`. Use this for a run that makes something not in the catalog yet, whose labels name the environment. `tier("")` is `""`. An Environment without a usable tier makes the condition [fail](#if-a-condition-fails).

**Ask for the tier, not for an environment by name.** The condition then holds for `prod-eu` and `prod-jp`, and for the next production environment you declare.

**Protect your Environments.** Whoever can change one's `tier`, or an entity's `spec.environment`, changes what counts as production. Keep Environments where only the platform's owners can write, and review changes of `environment`.

### Inside a domain or system: `within(s)`

True when the resource is a catalog entity inside `s`, at any depth. This holds for a domain's subdomains, their systems and subsystems, and all their components:

```cel
within("domain:commerce")
```

- `s` must name its kind. Without a namespace it is in `default`.
- The entity itself isn't inside itself. A resource that is no catalog entity is inside nothing.
- If you write out an `s` that nothing in the catalog is inside, the policy page shows a problem. So you see a typo.
- To ask about another entity, name it first: `within(context.target, "domain:payments")`.
- It follows `partOf` relations and a group's `parent`, as a [selector's `within`](../../../kigumi/docs/catalog-entities.md#entity-selectors) does. It sees the whole hierarchy, whoever asks.

**Ask by what holds an entity, not by a list of systems.** The rule then covers the next system as soon as someone puts it in the domain.

## Example: a change freeze

```yaml
# No production workflow runs during a change freeze, except by release managers.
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

A run is on production in two cases:

- An entity it touches is in a production environment.
- Its labels name a production environment. This is for a run that makes something not in the catalog yet. The labels come from the Workflow's `spec.labels`, such as `environment: "{values.ENVIRONMENT}"`.

## What a condition can trust

**Entities are the catalog's.** The plugin reads the resource and each entity in the context from the catalog itself, in full. What the caller sent about them counts for nothing. They include refs the user may not read.

**The rest is what the calling plugin tells about its own action:** `context.labels`, `context.trigger`, and which entities it names. The plugin that owns a permission enforces it. So a policy can't catch a plugin that leaves something out.

Write rules that deny when a fact is missing. This one also stops a run that names no target:

```yaml
- effect: deny
  subjects: ["*"]
  permissions: [workflow.run.start]
  when: >-
    activeDuring("schedule:default/change-freeze") &&
    (!has(context.target) || context.target.?spec.?environment.orValue("") == "environment:default/prod")
```

What a plugin can do for a person is limited by the [`delegation`](../../../kigumi/docs/plugins/permissions.md#delegation) in its manifest. What it can do as itself is limited by [the rules that name it](policies.md#plugins).

The exact rules for how entities are read are in the [reference](reference.md#how-entities-are-read).
