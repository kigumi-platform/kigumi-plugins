# Checks

The plugin checks each Workflow in the catalog. A mistake shows on the Workflow's page, and in `kigumi catalog validate --server`, before someone meets it in a form. Checks never block anything.

The form and the checks read a Workflow with the same code. A problem shown here is what the form does.

Each problem names the field it is about, such as `spec.fields.SERVICE.where`.

## Entity fields

Under `spec.fields.<NAME>`. See [Pick entities](forms.md#pick-entities).

| Problem | Severity |
|---|---|
| The form can't use the field. See the list below. One problem for each field. | error |
| The Workflow has more than 20 entity fields. | error |
| `where` in some fields use each other's values in a circle. | error |
| `where` reads the entity of a field (`{entities.X...}`) that isn't an entity field, is `multiple` or has `discover`. | error |
| `where` reads the entity the run is for (`{name}`), but the Workflow has no `targets`. The field then takes nothing. | error |
| No plugin declares the permission in `requires`. Skipped when core can't tell. | warning |

The form can't use a field with:

- a name that isn't a field name
- no `entity`, or kinds that aren't kinds
- `maxItems` outside 1 to 50
- a `requires` that isn't a permission name
- a `where` that doesn't parse

## Picker fields

Under `spec.fields.<NAME>.picker`. See [Pick something else](forms.md#pick-something-else).

| Problem | Severity |
|---|---|
| The form can't use the field. See the list below. One problem for each field. | error |
| The `source` plugin has no pickers, not this one, or doesn't take a parameter given. Skipped while it can't be asked. | error |
| `source` is this plugin's own picker for entity fields. | error |
| A parameter reads the entity the run is for, but the Workflow has no `targets`. | error |
| `name` isn't a named picker that this plugin can use. | warning |

The form can't use a field with:

- no `name` or `source`
- a parameter that isn't one, or that is kept for the caller or the picker element
- a template that doesn't parse
- `entity`, or its options, next to `picker`

## Targets and prefill

See [Start it from an entity](forms.md#start-it-from-an-entity).

| Field | Problem | Severity |
|---|---|---|
| `spec.targets[<i>]` | It selects no entity: a misspelt key, a `filter` that doesn't compile, or a kind that needs its group. | error |
| `spec.prefill.<FIELD>` | The template doesn't parse, so the field stays empty. | error |
| `spec.prefill` | The Workflow has no `targets`, so it fills in nothing. | warning |

## Triggers

Under `spec.triggers[<i>]`. See [Triggers](triggers.md).

| Field | Problem | Severity |
|---|---|---|
| `with.<FIELD>` | The template doesn't parse, so the field is empty in its runs. | error |
| `event.entities` | It isn't an entity selector, or uses `me` or `my-groups`. It takes no event. | error |
| `when` | It doesn't compile, or isn't true or false. It starts nothing. | error |

## Suspend

`spec.suspend.until`. See [Suspend a schedule](run-gate.md#suspend-a-schedule).

| Problem | Severity |
|---|---|
| `enabled` is false, so `until` is ignored. | warning |
| It has passed, so scheduled runs go on again. Remove `spec.suspend`. | warning |

## What others check

- **The catalog** warns about a kind in a selector that it doesn't have.
- **The engine** checks what only it can: the form fields in `spec.steps`, and a `{values.X}` for a field its workflow doesn't take.
