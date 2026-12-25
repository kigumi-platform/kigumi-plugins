# Forms

For people who write Workflows. The engine owns a form's fields, their types and their limits. The Workflow arranges them, and can make a field smarter:

| You want | Write |
|---|---|
| Fields on pages | `spec.steps` ([quick start](../README.md#quick-start)) |
| People to pick catalog entities | [`entity`](#pick-entities) |
| People to pick something else, such as a region | [`picker`](#pick-something-else) |
| Fields filled in from the entity the run is for | [`targets` and `prefill`](#start-it-from-an-entity) |

The [Workflow reference](../../../kigumi/docs/catalog-entities/workflow.md) lists every field. [Workflow fields](../../guides/workflow-fields.md) has the rules behind the fields, and [Pickers](../../guides/pickers.md) covers pickers on any page.

## Pick entities

`spec.fields` turns a text field of the engine into one that takes catalog entities:

```yaml
spec:
  fields:
    ENVIRONMENT:
      entity: {kinds: [environment], tiers: [production, staging]}
    NOTIFY:                          # people and teams, no bots, up to 5
      entity:
        kinds: [user, group]
        not: [{types: [bot]}]
      multiple: true
      maxItems: 5
    SERVICE:                         # services of the user's teams, with no errors
      entity:
        kinds: [component]
        types: [service, website]
        owners: [my-groups]
        problems: no-errors
        annotations: {pagerduty.com/service-id: "*"}  # with the annotation, any value
    TEAM:                            # a group the user is a member of
      entity:
        kinds: [group]
        relations: [{type: hasMember, targets: [me]}]
```

| Field | Meaning |
|---|---|
| `entity` | Which entities it takes. An [entity selector](../../../kigumi/docs/catalog-entities/selectors.md) with 1 to 20 `kinds`. Required. |
| `multiple` | Takes several. |
| `maxItems` | How many a multiple field takes, 1 to 50. Default 10. |
| `where` | Narrows the choice by [other fields](#depend-on-another-field). |
| `requires` | A permission the user must hold on [each entity they pick](#only-what-the-user-may-use). |
| `discover` | Also offers entities the user may [only find](#entities-the-user-may-only-find). |

What people see:

- Suggestions as they type, from the entities the selector selects and they may read. Their [starred entities](../../catalog/README.md#starred-entities) come first.
- The same rows as in the catalog, with badges, owner and environment. What they picked shows as chips.

`me` and `my-groups` are the person starting the run. A ref typed without a kind takes the first of `kinds`.

**The run gets full refs,** such as `environment:kigumi-system/prod`, separated by commas when `multiple`.

**The engine checks every value again** when the run starts, as the user. It takes a value exactly when the form offered it. It refuses one the user can't read or the selector doesn't select, and names it.

Policies see the entities in full, as `context.fields` and in `context.entities`. A rule can then tell where a run promotes to from where it promotes from.

### Depend on another field

`where` is a second selector whose strings are filled in for each run:

```yaml
spec:
  fields:
    TEAM:
      entity: {kinds: [group]}
    SERVICE:                         # services of the team just picked
      entity: {kinds: [component]}
      where:
        owners: ["{values.TEAM}"]
    ENVIRONMENT:                     # the environment that service is in
      entity: {kinds: [environment]}
      where:
        names: ["{entities.SERVICE.spec.environment|name}"]
```

It can read the entity the run is for (`{name}`), another field's value (`{values.TEAM}`), or a field of the entity picked there (`{entities.SERVICE...}`).

Until it can be filled in, the field offers nothing and says why, such as "Choose Team first". [Workflow fields](../../guides/workflow-fields.md#fields-that-depend-on-others) has the rules.

### Only what the user may use

Reading an entity is not the same as being allowed to use it. Everyone may see production; not everyone may restart it. `requires` names a permission the user must hold on each entity they pick:

```yaml
spec:
  fields:
    ENVIRONMENT:
      entity: {kinds: [environment]}
      requires: workflows.field.use
```

The plugin declares `workflows.field.use` for this. A [policy](../../permission-rbac/docs/policies.md) decides who holds it. The check has:

- **The resource:** the entity picked, in full, of type `catalog-entity`.
- **The context:** `workflow`, the Workflow in full; `field`, the field's name; `target`, the entity the run is for in full. `target` is left out when there is none.

An entity they may not use is still listed, greyed out: "You don't have permission to use this here". It never names a rule. The engine checks again when the run starts, is retried or is run again.

| `permission.v1` | The form | The engine |
|---|---|---|
| Can't answer | Greys out every row: "Permissions can't be checked right now" | Refuses the run |
| Isn't installed | Offers everything | Takes everything |

### Entities the user may only find

In a closed catalog, people can find some entities without reading them (`catalog.entity.discover`). A request for access has to name exactly those:

```yaml
spec:
  fields:
    COMPONENT:
      entity: {kinds: [component]}
      discover: true
```

Such an entity shows as a row tagged "Limited", with only its ref, name or title, kind and owner. Without the permission, people find none.

- **Keep the selector simple.** They are found only by `kinds`, `namespaces`, `names`, `owners` and the text typed. A field narrowed by anything else offers only what the user may read.
- **The run gets the full ref,** and nothing else about the entity. The engine reads it in full only to check permissions. It can log which refs the user could only find.
- **Not with `requires`,** which needs the entity in full.
- **Only the Workflow can turn it on.** A page can't ask for it.

## Pick something else

A `picker` field takes what any picker offers, such as a region from [picker-static](../../picker-static/README.md):

```yaml
spec:
  targets:
    - {kinds: [component]}
  fields:
    REGION: {picker: {name: region}, multiple: true, maxItems: 3}
    SIZE:
      picker:
        source: picker-static/sizes
        params: {lifecycle: "{spec.lifecycle}"}   # from the entity the run is for
```

When the entity has nothing for a parameter, the field takes nothing and says why.

When the run starts, the engine asks the picker about each value, as the user. It refuses what the picker wouldn't offer. [Workflow fields](../../guides/workflow-fields.md#workflow-picker-fields) has the rest.

## Start it from an entity

`targets` names the entities a Workflow is for. `prefill` fills in fields from the one it is started on:

```yaml
kind: Workflow
spec:
  targets:
    - {kinds: [component], types: [service]}
  prefill:
    SERVICE: "{name}"
    ENV: "{labels.env}"
```

The Workflow then shows on the **Workflows** tab of those entities, where the operator has [turned the tab on](../README.md#workflows-on-entity-pages). The form opens in a dialog. A Workflow without `targets` shows only on the Workflows page.

**Targets** are [entity selectors](../../../kigumi/docs/catalog-entities/selectors.md). One match is enough.

- For a kind that isn't built in, write its group: `policy.rbac.kigumi`, not `policy`.
- A target that isn't a valid selector selects nothing.
- `tiers`, `problems`, `me`, `my-groups` and `filter` are asked of the catalog, as the user. If the catalog can't answer, that target selects nothing.

**Prefills** are [templates](../../guides/expressions.md#templates) of the entity's fields.

- A filled-in field is locked. The engine enforces it: it fills in the value when it is left out, and refuses another one. Starting the run through the API is no way around it.
- When the entity has no value for a field, the field stays editable. A template that doesn't parse fills in nothing and is logged.

## The field picker

For people who write pages. The plugin provides the [`picker.v1`](../../../kigumi/spec/capabilities/picker.v1/openapi.yml) picker behind entity fields:

```html
<kigumi-picker source="workflows/field" workflow="workflow:default/restart-service" field="SERVICE">
  <input name="SERVICE">
</kigumi-picker>
```

| Parameter | Meaning |
|---|---|
| `workflow` | The Workflow's ref. |
| `field` | The field's name in `spec.fields`. |
| `values` | What the form has in the fields this one depends on, as repeated `NAME=value` pairs. `NAME=` is an empty field. |
| `target` | The ref of the entity the form is for, if any. |

- **`404 picker_not_found`:** the user can't read the Workflow, or it has no such field.
- **`400 bad_param`:** a malformed or repeated pair, more than 20 pairs, or a value over 4096 bytes. Also a `target` that isn't a ref, or that the user can't read when the field needs it. Names the field doesn't depend on are ignored.

**`lookup`** names the values a form already has, such as ones filled in from the entity:

| Value | Answer |
|---|---|
| Not there, not a ref, or not readable by the user | `missing`, all alike |
| Readable, but not one the field takes now | Named, and disabled as not offered here |
| Not one the user may use (`requires`) | Named, and disabled with the reason |

A form shows one page at a time. Give a field that depends on one from another page its value in a hidden control, so `depends` finds it.

In Go, the picker and the engines share [`sdk/go/workflowfields`](../../sdk/README.md), so they always agree.
