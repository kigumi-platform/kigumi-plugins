# Workflow fields

The rules behind a Workflow's `entity` and `picker` fields. To write your first form, start with [Forms](../workflows/docs/forms.md).

## Workflow entity fields

An `entity` field takes catalog entities. Its value is an [entity selector](pickers.md#the-entity-selector):

<!-- test: sdk/go/workflowfields -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: promote-service
spec:
  owner: platform
  engine: workflow-dagu
  workflow: promote-service
  fields:
    ENVIRONMENT:                     # one production or staging environment
      entity: {kinds: [environment], tiers: [production, staging]}
    SERVICE:                         # services of the user's teams, with no errors
      entity:
        kinds: [component]
        types: [service]
        owners: [my-groups]
        problems: no-errors
    NOTIFY:                          # people and teams, up to 5
      entity:
        kinds: [user, group]
        not: [{types: [bot]}]
      multiple: true
      maxItems: 5
```

- **`multiple`** takes several, up to `maxItems`: 1 to 50, and 10 when you leave it out. They go to the engine separated by commas.
- **The engine's own field must be text.**
- **The engine checks every value again** when the run starts. It asks the catalog the same question as the form, as the user, so it takes exactly what the form offered.

## Workflow picker fields

A `picker` field takes the values of any [picker](pickers.md), such as regions, sizes or repositories:

<!-- test: sdk/go/workflowfields pickers -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: add-cache
spec:
  owner: platform
  engine: workflow-dagu
  workflow: add-cache
  targets:
    - {kinds: [component]}
  fields:
    REGION:                          # kigumi.yml's region, up to 3
      picker: {name: region}
      multiple: true
      maxItems: 3
    SIZE:                            # the sizes for the component's lifecycle
      picker:
        source: picker-static/sizes
        params: {lifecycle: "{spec.lifecycle}"}
        depends: [REGION]            # REGION's value goes to the picker too
```

Use a [named picker](pickers.md#named-pickers), or `source` with `params`.

- **`params`** are [templates](expressions.md#templates) of the entity the run is for. When the entity has no value for one, or there is no entity, the field takes nothing and the form says why.
- **`depends`** sends other fields' values [to the picker](pickers.md#depend-on-other-fields).
- **A named picker** takes its parameters from kigumi.yml, never from the Workflow.
- **Parameters can't be named** `q`, `limit`, `cursor`, `value`, `values`, `name`, `source` or `label`, or start with `data-` or `aria-`. Attributes that every HTML element has, such as `class` and `title`, are taken too.
- **`entity`, `requires`, `discover` and `where`** don't work here.
- **The engine's own field must be text.**

The engine asks the picker about each value, as the user, when the run starts, is retried or is run again. It refuses the run when a value is missing or disabled, or when the picker can't answer. So the picker must have `lookup`.

## Only what the user may use

A selector can't tell who may use an entity. Give the field a permission with `requires`:

<!-- test: sdk/go/workflowfields requires -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: restart-service
spec:
  owner: platform
  engine: workflow-dagu
  workflow: restart-service
  fields:
    ENVIRONMENT:                     # any environment the user may read, but only those they may use
      entity: {kinds: [environment]}
      requires: workflows.field.use
    NOTIFY:                          # no requires: whatever they may read
      entity: {kinds: [user, group]}
      multiple: true
```

[Forms](../workflows/docs/forms.md#only-what-the-user-may-use) explains what the policy sees and what people see.

The form and the engine ask the same question. The engine's answer is the one that counts. A value the user can't use gives `you don't have permission to use <ref> for this field`, and never why. If the check can't be answered, the run is refused.

## Fields that depend on others

`where` narrows a field by another field, or by the entity the run is for:

<!-- test: sdk/go/workflowfields where -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: restart-team-service
spec:
  owner: platform
  engine: workflow-dagu
  workflow: restart-team-service
  targets:
    - {kinds: [system]}
  fields:
    TEAM:                            # any group
      entity: {kinds: [group]}
    SERVICE:                         # a service of that team, in the system the run is for
      entity: {kinds: [component], types: [service]}
      where:
        owners: ["{values.TEAM}"]
        systems: ["{name}"]
    ENVIRONMENT:                     # the Environment that service runs in, read from it
      entity: {kinds: [environment]}
      where:
        namespaces: ["{entities.SERVICE.spec.environment|namespace}"]
        names: ["{entities.SERVICE.spec.environment|name}"]
```

| In a string | Is |
|---|---|
| `{values.TEAM}` | What the form has in `TEAM`. For an entity field, its full refs. |
| `{name}`, `{spec.system}`, `{labels.env}` | A field of the entity the run is for. |
| `{entities.SERVICE.spec.environment}` | A field of the entity picked in `SERVICE`. |

[Templates](expressions.md#templates) has all fields and pipes. An entity must fit both `entity` and the filled-in `where`.

**In `where` you can use** `types`, `lifecycles`, `namespaces`, `names`, `tags`, `labels`, `annotations`, `owners`, `systems`, `environments`, `within`, `relations` and `fields`. For example, `within: ["{values.DOMAIN}"]` is everything inside the chosen domain.

**You can't use** `kinds`, `tiers`, `problems`, `groupDepth`, `not` or `filter`, nor a field that `entity` has too. Only `relations` can be in both, and then all must hold.

### When something is missing

While a value is missing, the field offers nothing:

| Missing | The form shows | The engine refuses a value with |
|---|---|---|
| `TEAM` is empty | "Choose Team first" | `depends on TEAM, which is empty` |
| The service has no environment | "What you chose in SERVICE has no spec.environment" | `the entity in SERVICE has no spec.environment` |

### Rules

- **`{entities.X...}`** needs `X` to be an entity field of the same Workflow that takes one entity and doesn't `discover`. It reads that entity as the user sees it. It never reads on to the entities that one names.
- **Several values:** when `TEAM` is `multiple`, an item that is only `"{values.TEAM}"` becomes one item for each team.
- **Circles** are refused, also a field that depends on itself. Otherwise the order doesn't matter.
- **When a field changes,** the form removes what no longer fits.

## Anything else: filter

When the selector's fields can't say it, write a [CEL expression](expressions.md#selector-filters):

<!-- test: sdk/go/workflowfields filter -->
```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: deploy-service
spec:
  owner: platform
  engine: workflow-dagu
  workflow: deploy-service
  fields:
    SERVICE:                         # a service that depends on something, as the user sees it
      entity:
        kinds: [component]
        filter: "entity.spec.type == 'service' && entity.relations.exists(r, r.type == 'dependsOn')"
```

It sees the entity as the user does. An entity it fails on, such as one without the field it reads, isn't offered. An expression that doesn't compile is a problem with the Workflow.

`filter` also works in a page layout's `match` and in the catalog's `queryEntities`. It never works on a page's `<kigumi-picker>`.

## Mistakes show on the Workflow

A Workflow with a mistake still loads. The mistake shows with it in the catalog, at its field, such as `spec.fields.TEAM.where.owners`. `kigumi catalog validate --server` finds it before you merge.

| Mistake | Found by |
|---|---|
| `fields`, `targets` or `prefill` that the form can't use | workflows |
| A picker that isn't there, or a parameter it doesn't have | workflows |
| A `where` that reads the run's entity, without `spec.targets` | workflows |
| `requires` with a permission nobody declares: every entity is disabled | workflows, as a warning |
| A kind the catalog doesn't load | the catalog, as a warning |
| `{values.X}` for a field the form doesn't have | the engine |
