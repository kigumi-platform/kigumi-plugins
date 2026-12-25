# Entity picker

The parameters and answers of the catalog's `entity` picker. The [Pickers guide](../../guides/pickers.md) shows how to put a picker on a page.

```html
<kigumi-picker source="catalog/entity" kind="component" owner="my-groups" lifecycle="production">
  <input name="service">
</kigumi-picker>
```

It provides [`picker.v1`](../../../kigumi/spec/capabilities/picker.v1/openapi.yml). With nothing typed, it offers the first entities. With text, it [searches as the list does](reference.md#search-and-selectors). The person's [starred entities](reference.md#starred-first) come first.

A picker is a help for the person, not a check. Whoever takes the value must check it again.

## Narrow what it offers

The parameters are an [entity selector](../../../kigumi/docs/catalog-entities.md#entity-selectors) in the form of a query string. Names are in lower case, as HTML attributes are. An entity must match all of them.

| Parameter | Takes |
|---|---|
| `kind`, `type`, `lifecycle`, `tier`, `namespace`, `name`, `tag` | Values, separated by commas. Any can match. |
| `owner`, `system`, `environment` | Refs, separated by commas. |
| `within` | Refs with their kind, such as `domain:commerce`. Takes everything inside, at any depth. |
| `label`, `annotation` | `key=pattern`, such as `env=prod*`. |
| `field` | `path=pattern`, such as `spec.region=eu-*`. |
| `relation` | `type:target`, such as `hasMember:me`. |
| `problems` | `none` or `no-errors`. |
| `group-depth` | How many levels of parent groups `my-groups` adds, 0 to 5. |

- Repeat `label`, `annotation`, `field` or `relation` to add more. All must match.
- Patterns are globs.
- `owner` and the targets of `relation` take `me` and `my-groups`. They come from the person's verified identity, never from the parameter.
- `limit` asks for 1 to 50, and `cursor` for the page after a `nextCursor`.
- A parameter the picker doesn't have, or a bad value, is `400 bad_param`.

## Offer only what the person can use

`requires` names a permission the person must hold on what they pick:

```html
<kigumi-picker source="catalog/entity" kind="component" requires="workflows.field.use"><input name="service"></kigumi-picker>
```

The catalog checks it for the whole page in one call, with the full entity as the resource and no context. An entity that fails is still listed, but can't be picked. It shows "You don't have permission to use this here".

If permissions can't be checked, no suggestion can be picked: "Permissions can't be checked right now". The picker itself still answers.

## Entities people can only find

`discover="true"` also offers entities the person can [find but not read](permissions.md#finding-an-entity-without-reading-it). Use it for a field that only names an entity, such as an owner, when your server accepts such a ref.

- They are marked `limited`. A suggestion has only its ref, title or name, kind, owner and page.
- They are found only with the parameters `kind`, `namespace`, `name` and `owner`, and by text in the name or title.
- `discover` with `requires` is `400 bad_param`, since that check needs the full entity.
- A cursor made with `discover` doesn't work without it, or the other way round.

## What a suggestion holds

| Field | Holds |
|---|---|
| `value`, `label` | The ref, and the title or name. |
| `group` | Its kind. |
| `badges` | Its tier and lifecycle. |
| `detail` | Its owner, system, environment and description, and what it is an instance of. Only what the person can read. |
| `href` | Its page. |
| `problems` | How many errors it has. |

## Values that are already saved

`lookup` names stored values, in the order given:

| The value | The answer |
|---|---|
| Is offered | As suggested. |
| Can be read, but these parameters leave it out | Disabled, "Not offered here". It keeps its name but can't be picked again. |
| Fails `requires` | Disabled, as above. |
| Doesn't exist, or can't be read | `missing`. The two look the same. |

With `discover`, a value the person can only find is named too.

## A "Create new" link

Set `pickerCreateHref` in the catalog's [config](../README.md#configuration) to end the list with a "Create new" link. It shows when no suggestion is what was typed.

The catalog has no page that creates entities, so point it at yours, such as a [Workflow](../../workflows/README.md)'s page.
