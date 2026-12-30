# Catalog reference

How the catalog reads its sources, the `catalog.v1` API, how search works, and the problems it reports.

These have pages of their own:

- [Permissions](permissions.md): what people see, and what happens when permissions can't be checked.
- [Defaults and checks](defaults-and-checks.md): plugins that fill in and check entities, and checking files in CI.
- [Entity picker](picker.md)
- [Entity pages](entity-pages.md) and [their extensions](entity-extensions.md)

## Sources

A source is a plugin that provides [`catalog-source.v1`](../../../kigumi/spec/capabilities/catalog-source.v1/openapi.yml). On start and every `refresh`, the catalog asks core which are installed. It then asks each for its documents, all at once, with a timeout of 30 seconds. It sends the `ETag` of the last answer, so an unchanged source costs nothing.

After a change, the catalog builds its whole index again and swaps it in at once. Nobody sees a half-loaded catalog.

Each entity shows where it came from as `Source`, with the plugin, location and line: `catalog-source-git:services/payments.yaml:12`.

### When a source is down

| What happens | What the catalog does |
|---|---|
| A source fails, times out or answers nonsense | Keeps its last good documents, and shows the problem `source <plugin> unavailable: <reason>` until it answers. |
| Core no longer lists a source | Drops it with its entities. |
| Core can't list the sources | Keeps asking the ones it had, and shows `cannot list catalog sources`. |

### While the catalog starts

The plugin is healthy once the sources are listed and each has answered once, even with an error. The first page is then not half empty. Until its first load, the API answers `503 not_configured`.

A git source that is still cloning adds no entities yet, so an entity you can't find might still come. `complete` in the API's answers tells you: it is `true` once every source, and every [defaults provider](defaults-and-checks.md#entity-defaults), has answered well once.

- Wait for `complete` before you act on an entity being absent.
- It stays `true` when a source that has answered fails later, since its documents stay.
- A source added later makes it `false` until it answers.

### The same entity twice

The definition of the highest precedence wins. A source sets one for its documents:

| Precedence | For |
|---|---|
| `curated` (the default) | Files people write. |
| `synced` | Copies from another tool, such as calendars. |
| `observed` | What was seen, such as people who signed in. |

A lower one gives way without a problem. Of the same precedence, the first wins, in the order of the sources and then of the locations. The other is a problem that names both places.

## API (`catalog.v1`)

The [contract](../../../kigumi/spec/capabilities/catalog.v1/openapi.yml) has every field and error. Plugins call it through core at `/_kigumi/cap/catalog.v1/`, and browsers at `/api/_cap/catalog.v1/`.

| Call | Gives |
|---|---|
| [`GET entities`](#list-entities) | Entities, by filters |
| [`POST entities/query`](#query-entities) | Entities, by selector and search text |
| [`GET entities/{kind}/{namespace}/{name}`](#get-one-entity) | One entity |
| `GET ancestors` | What each entity is inside, at any depth, nearest first |
| `GET outline` | Every entity of the kinds you name, in short: title, owner and what it is inside |
| `GET problems` | [Problems](#problems) |
| `POST repositories/lookup` | The entities kept in a repository, and [which ones a change touches](../../guides/repositories.md#what-a-change-touches-in-ci) |
| `POST check` | What files would load as, and [what is wrong with them](defaults-and-checks.md#check-files) |
| `GET kinds`, `GET schema` | [The kinds it loads](#kinds-and-schema) |

`ancestors` follows the hierarchy as a selector's `within` does, so plugins that read it agree with the catalog. permission-rbac's `within` uses it. It has an `ETag`, and answers `304` while nothing changed.

`outline` is for pages that count and group entities, such as the levels of each team on the Scorecards page. It has an `ETag` too.

Errors look like `{"error": {"code": "...", "message": "..."}}`.

### List entities

```http
GET /_kigumi/cap/catalog.v1/entities?kind=component&owner=team-a&label=env=prod
```

```json
{"items": [...], "total": 12, "complete": true}
```

An entity must match every filter you give.

| Filter | Matches |
|---|---|
| `kind` | A kind, in any letter case. Leave out its group, as in `policy`, while only one loaded group has it. |
| `namespace` | The namespace, in any letter case. |
| `owner` | A full or short group ref. One you can't read matches nothing. |
| `type`, `lifecycle` | `spec.type` and `spec.lifecycle`, in any letter case. |
| `tag` | One of `metadata.tags`, exactly. |
| `label=key=value` | A label. Can repeat. |
| `annotation=key=value` | An annotation, exactly. `annotation=key` matches any value. Can repeat. |
| `email` | `spec.profile.email` of a User or Group, in any letter case. |
| `q` | [Search text](#search-and-selectors). |

Page with `limit`, 100 by default and at most 1000, and `offset`. Without `q`, entities are in order of kind, namespace and name.

A bad filter, or a kind the catalog doesn't load, gives `400 bad_filter`.

Core can use `email` and `annotation` to find the `User` of someone who signs in, for example by `github.com/user-login`.

### Query entities

```http
POST /_kigumi/cap/catalog.v1/entities/query

{"selector": {"kinds": ["component"], "owners": ["my-groups"]}, "q": "pay", "limit": 20}
```

```json
{"items": [...], "nextCursor": "...", "complete": true}
```

You get the entities the [selector](../../../kigumi/docs/catalog-entities.md#entity-selectors) picks and `q` finds, best first.

| Add | For |
|---|---|
| `cursor` | The next page. |
| `starred: true` | The person's [starred entities first](#starred-first). |
| `discover: true` | Also entities they can [find but not read](permissions.md#finding-an-entity-without-reading-it), marked `limited`. |
| `rows: true` | Each item's `row`: the suggestion the [entity picker](picker.md) shows for it. Use it to draw catalog entities in a picker of your own. |

**Paging.** There is no total. Send `nextCursor` back with the same selector, `q` and `starred`, else you get `400 bad_cursor`. A cursor still works after the catalog loads again. A full page can lead to an empty one, when the person can't read what is left.

Permissions are checked in batches of 100 until the page is full, so a short page checks few entities. A query over 50,000 entities takes 20 to 45 ms.

### Get one entity

An unknown entity is `404 entity_not_found`. While the catalog isn't [complete](#while-the-catalog-starts), it is `503 not_complete`: ask again.

Entities come with what [defaults providers](defaults-and-checks.md#entity-defaults) filled in. `defaults` lists those fields:

```json
{"defaults": [{
  "path": ["metadata", "labels", "env"],
  "plugin": "catalog-defaults",
  "rule": "defaultrule.defaults.kigumi:kigumi-system/env-from-namespace"
}]}
```

- `rule` is left out when no rule set it, or when you can't read the rule.
- `from` is the entity the value was taken from, such as an Instance's owner from its component.
- `stale: true` marks the provider's last answer, kept while it can't be asked.

## Search and selectors

The list, `queryEntities` and the entity picker search in the same way. Text is split on spaces. An entity must have every word, in any order and any letter case, in one of:

- its name, title or description;
- the display name or email of a User or Group.

Each word ranks the entity, and the ranks add up:

1. Its ref or name is exactly the word.
2. Its name starts with the word.
3. A word of its title or display name starts with it.
4. The word is anywhere else.

Ties are in order of kind, namespace and name.

### What selectors can ask

The catalog answers some [selector fields](../../../kigumi/docs/catalog-entities.md#entity-selectors) that an entity's YAML doesn't have:

- **`tiers`:** an Environment's own tier, or that of the Environment the entity is in.
- **`problems`:** `none`, or `no-errors` for no problem of severity `error`. It counts the catalog's own checks and the validators'.
- **`me` and `my-groups`:** the person asking. Their groups come from `memberOf` on their User entity. `groupDepth` adds parent groups.

A kind the catalog doesn't load selects nothing.

`me` and `my-groups` come from the verified `X-Kigumi-Identity`, never from the request. Without a person, or for a guest, they select nothing. The catalog checks the identity only when the selector needs it:

- An invalid identity is `401 invalid_identity`.
- If core's keys can't be reached, it is `503 identity_unavailable`.

### Selectors and hidden entities

A selector in a request reads each entity as the person can see it. Refs and relations to entities they can't read are left out, so nobody can probe for a hidden owner or environment.

The same holds for a [`filter`](../../guides/expressions.md#selector-filters), CEL over `entity` and `user`. `tier()` of an Environment they can't read is an error.

- A filter that errors for an entity, costs more than 10000 or gives no bool leaves that entity out. The query still answers.
- A filter that doesn't compile is `400 bad_selector`.
- The picker takes no filter in its query string.

Selectors in the catalog's own config, for layouts, tones and extensions, are the operator's. They match the whole entity. Only their `filter` reads the person's view.

### Starred first

With `starred: true`, and always in the entity picker, the person's [starred entities](../README.md#starred-entities) come first:

- Without `q`, the first 10 that the selector picks, in the catalog's order.
- With `q`, all that match, best first.

The rest follow, and no entity comes twice. Starred ones are marked `starred`.

Only stars of entities they can read now count. A star of a hidden or deleted entity changes nothing in the answer, not even the cursor. A call without a person, a guest, a service account or an identity that can't be checked has no stars.

Starring or unstarring between pages makes the cursor `400 bad_cursor`. Ask for the first page again.

## Stars API

The plugin's own API, for its pages, under `/api/catalog` ([openapi.yml](../openapi.yml)). It acts for the signed-in user.

| Call | Does |
|---|---|
| `GET stars` | Lists your starred entities that you can read now, the latest first. Empty for guests, service accounts and calls without a user. |
| `PUT stars/{kind}/{namespace}/{name}` | Stars one. Starring it again changes nothing. |
| `DELETE stars/{kind}/{namespace}/{name}` | Unstars one, whether or not it is there. |

Both changes answer `204`, or:

| Error | When |
|---|---|
| `404 entity_not_found` | It doesn't exist or you can't read it. The answer is the same for both. |
| `503 not_complete` | It isn't there, and the catalog hasn't read every source yet. |
| `409 too_many_stars` | You have 200, counting those you can't see now. |
| `403 forbidden` | You are a guest, a service account or no user, or the call comes from another site's page. |
| `503 store_unavailable` | The plugin's database is down. |
| `503 stars_unavailable` | The plugin has neither a data directory nor a database. |

## Kinds and schema

`GET /api/_cap/catalog.v1/kinds` lists the kinds the catalog loads: the built-in ones, then those of `extraKindSchemas`. Each has its ref, group, versions, and the fields that hold refs. A tool can learn from it which kinds exist and how they relate.

`GET /api/_cap/catalog.v1/schema` gives the entity contract as one JSON Schema, extra kinds included. Add `?kind=policy.rbac.kigumi` for one kind. An unknown kind, or one that several groups have, is `404 unknown_kind`.

To use the schema in your editor, run `kigumi catalog schema --server <url>`.

## Problems

Bad input never stops the catalog. It shows on the Problems page, `/catalog/problems`, on the page of the entity it is about, and in the API:

```json
{"source": "catalog-source-git:services/payments.yaml", "line": 12, "severity": "error",
 "message": "...", "entity": "component:default/payments", "field": "spec.owner"}
```

- **`error`:** the catalog doesn't load something as written.
- **`warning`:** it loads it anyway, such as without an `editUrl` it can't use.

| `source` | The problem is in |
|---|---|
| `<plugin>:<location>` | A document. `line` is where it starts, or 0. |
| `<plugin>` | A source that is down. |
| empty | The catalog itself. |

The catalog reports:

- what a source couldn't read, such as invalid YAML, an unreadable file or a failed fetch;
- a source, a defaults provider or a validator that is down;
- a document that isn't a mapping, or has a missing or unknown `apiVersion`, `kind`, name or namespace;
- malformed refs, and refs to entities that don't exist. The relation is still listed;
- [the same entity twice](#the-same-entity-twice), [loops](kinds.md#nothing-can-be-inside-itself), and entities nested deeper than `hierarchy.warnDepth`;
- what [validators](defaults-and-checks.md#validators) find. These have a `plugin`, and often the `rule` that was broken.

Deep nesting is only a warning. `within` follows any depth, so a rule never stops applying below some level.

[Who sees which problems](permissions.md#problems) depends on their permissions.

### In a scorecard

A [scorecard](../../scorecards/README.md) can ask how many problems an entity has:

| Fact | Value |
|---|---|
| `facts.catalog.errors` | How many errors |
| `facts.catalog.warnings` | How many warnings |

They are unknown until every validator has answered, so a missing answer never looks like a clean entity.
