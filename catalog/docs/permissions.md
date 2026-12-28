# Permissions in the catalog

What people see of the catalog when a permission plugin, such as [permission-rbac](../../permission-rbac/README.md), is installed. Without one, everyone signed in sees everything.

| Permission | Allows |
|---|---|
| `catalog.entity.read` | Reading an entity |
| `catalog.entity.discover` | [Finding it](#finding-an-entity-without-reading-it) without reading it |
| `catalog.problems.read` | Seeing [every problem](#problems) |

To give access from an entity itself, use `metadata.access`: see [resource-side grants](../../permission-rbac/docs/policies.md#resource-side-grants-metadataaccess). Everyone who can read the entity can see it.

## What people can't read is hidden

- **Lists, filters and counts** hold only what the person can read. So do totals and pages in the API.
- **An entity they can't read** is `404 entity_not_found`, the same as one that doesn't exist.
- **Relations to it** are left out, in the API and on pages.
- **Fields that name it** are cut from the spec. A hidden `owner` is dropped, and a list such as `dependsOn` loses the item. That includes fields deep inside, such as a NotificationPolicy's `mute[].during`.

Refs to entities that aren't in the catalog stay. Other spec fields are answered as written.

## Finding an entity without reading it

With `catalog.entity.discover`, people can see that an entity exists and who to ask about it:

- **The list** shows its name, title and owner, marked Limited.
- **Its page** shows its ref and owner. The owner is a link if they can read it. The source, relations and tabs are `404`.

It is found only by what it shows. That is a filter on kind, namespace, name or owner, and a search that matches its name or title. Any other filter, or a match in a hidden field, never finds it. The list's kind, namespace and owner filters count found entities too. Its type, lifecycle and tag filters don't.

Everything else answers readable entities only. Two calls can ask for more: the [entity picker](picker.md#entities-people-can-only-find) with `discover=true`, and `queryEntities` with `discover: true`. A Workflow field that sets `discover` uses the second.

## Problems

Without `catalog.problems.read`, people see the problems of the entities they can read. A team sees its own, and a department its teams'.

A problem about no entity needs the permission. Examples are a file that can't be read, a source that is down and a validator that can't be asked.

The entity list's badge counts what the person can see. An entity's pages show its problems in a banner.

## When permissions can't be checked

The catalog never shows an entity it couldn't check. If the permission plugin fails, or takes over 2 seconds, the API answers `503 permission_unavailable` and pages show a 503.

A missing entity gets the same `503` then, so an outage doesn't show which ones exist.

If no permission plugin is installed, nothing is filtered. The catalog asks core again after 10 seconds, or when its config changes, in case one was added. Without `KIGUMI_CORE` it can't ask, and logs a warning at start.

## Calls without a user

A plugin's own call, without `X-Kigumi-Identity`, isn't filtered. Core uses this to look up users, and permission-rbac to read policies.

## How soon a change applies

A change applies as soon as the permission plugin has it. The catalog checks that the rules are still the same for every page, so it never shows something by old ones:

- **Its policies:** after its `pollInterval`, 10 seconds by default.
- **Policies kept in this catalog:** also after the catalog's `refresh`, and the source's own interval.
- **`plugin.access`:** core keeps answers for 10 seconds, so it can take about 20 seconds.

## How it asks

The catalog asks [`permission.v1`](../../../kigumi/spec/capabilities/permission.v1/openapi.yml) through core, with the person's identity:

| Check | Resource |
|---|---|
| `catalog.entity.read` | The entity: type `catalog-entity`, its ref, and the attributes the rules read. Also each entity its relations point to. |
| `catalog.entity.discover` | The same, only for entities they can't read. |
| `catalog.problems.read` | None. |

A list checks every match and everything those relate to, not only the page you see. In a large catalog that is a lot, so the catalog asks as little as it can:

- **It keeps a person's answers** for up to 10 minutes, as long as the permission plugin says its rules haven't changed. An entity that changes is asked about again.
- **It asks once** for entities the rules can't tell apart, such as all components of one owner.

This needs a permission plugin that says what its rules read, as permission-rbac does. With another, the catalog asks about every entity for every page. To add it to yours, see [Deciding permissions](../../../kigumi/docs/plugins/providing.md#deciding-permissions).

A policy that depends on the time (`now`, `activeDuring`) is asked about every time. One that reads the whole entity (`within`) is asked about for each entity. In a large catalog, use these only where you need them.
