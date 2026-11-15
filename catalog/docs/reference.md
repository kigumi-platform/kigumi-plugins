# Catalog reference

How the catalog reads its sources, the `catalog.v1` API, how permissions filter what users see, the UI's pages and the problems it reports.

## Sources

On start and every `refresh` the plugin asks core for the providers of `catalog-source.v1` (`GET /_kigumi/providers/catalog-source.v1`) and calls each one's `documents` operation through core (`GET /_kigumi/cap/catalog-source.v1@<plugin>/documents`), as itself, with `If-None-Match` set to the `ETag` of its last answer. Sources are polled in parallel, each with a 30 second timeout.

- A changed answer replaces that source's documents. After any change the whole index is rebuilt from every source's current documents and swapped in at once, so readers never see a half-loaded catalog. An unchanged source (`304`) costs nothing.
- A source that fails (an error status such as `503 source_unavailable`, a timeout, a malformed answer) keeps its last good documents and adds the problem `source <plugin> unavailable: <reason>` until it answers again.
- A source that is no longer listed is dropped with its entities. If the list itself cannot be fetched, the sources already known keep being polled and a `cannot list catalog sources` problem is shown.
- The plugin is healthy (`200`) once the sources are listed and each has answered once, successfully or with an error turned into a problem, so the first page is not half empty. Until its first poll the API answers `503 not_configured`.
- A source that answers only with errors, such as a git source still cloning, adds none of its entities until it answers, so an entity not listed may yet exist. The entities list says so: `complete` is `false` until discovery and every source it lists have answered successfully once, and stays `true` while a source that answered fails, since its last documents stay. Callers that act on an entity being absent, such as notifications falling back to a group's default routing, wait for it.

Each entity remembers where it came from, shown as `Source` on its page: `<plugin>:<location>` and the line, for example `catalog-source-git:services/payments.yaml:12`.

## API (`catalog.v1`)

Served under `/_kigumi/cap/catalog.v1/`; core calls it for other plugins and browsers.

- `GET entities?kind=&namespace=&owner=&type=&lifecycle=&tag=&label=k=v&annotation=k=v&email=&q=&limit=&offset=` returns `{"items": [...], "total": n}`. Filters combine with AND. `kind` is a kind as a ref names it, in any letter case: `component`, `policy.rbac.kigumi`, or `policy` while one loaded group has a Policy; a kind the catalog does not load, or one several groups have, gives `400 bad_filter`. `owner` takes a full or short group ref; an owner the caller may not read matches nothing. `type` and `lifecycle` match `spec.type` and `spec.lifecycle` exactly but case-insensitively; `tag` is one of `metadata.tags`, exactly. `label` can repeat. `email=<address>` matches `spec.profile.email` case-insensitively (User and Group entities). `annotation=<key>=<value>` matches `metadata.annotations` exactly, splitting on the first `=` after the key, and `annotation=<key>` matches entities that have the annotation with any value; it can repeat, and an empty key gives `400 bad_filter`. Core can use these two to find a person's `User` entity by email or by an annotation such as `github.com/user-login`. `q` matches name, title and description, case-insensitively. `limit` defaults to 100 and is at most 1000; a bad `limit`, `offset`, `owner` or `label` gives `400`. Items are sorted by kind, namespace, name.
- `GET entities/{kind}/{namespace}/{name}` returns the entity, or `404 entity_not_found`. `{kind}` is the kind ref, such as `component` or `policy.rbac.kigumi`; without the group while one loaded group has the kind.
- `GET problems` returns `{"items": [{"source", "line", "message"}]}`.

Errors look like `{"error": {"code": "...", "message": "..."}}`.

## Permissions

The plugin lists `permission.v1` under `optional` in its manifest and needs `KIGUMI_CORE` (set by core) to use it. For every UI request, and every API call that carries `X-Kigumi-Identity`, it asks the permission provider through core (`POST /_kigumi/cap/permission.v1/authorize`, forwarding the identity unchanged):

- `catalog.entity.read` on resource type `catalog-entity`, ref = the entity ref, attributes = the full entity JSON, one check per entity, in chunks of 1000. The entities list hides unreadable entities, and `total` and paging (`offset`, `limit`) apply to the readable matches. A single entity that is not readable is `404 entity_not_found`, the same as a missing one. The UI list, filter options and counts, and detail pages follow the same rule. For a get with an identity, a ref that does not exist is also put to the provider (one `catalog.entity.read` check on the ref, without attributes, answer ignored), so a provider outage gives `503` for missing and existing refs alike instead of revealing which exist.
- Relations never reveal unreadable entities: in the same batch the plugin also checks `catalog.entity.read` on every relation target that exists in the catalog (attributes = that target's full entity), and leaves out relations to targets the user may not read, in API responses and as rows or links in the UI. The ref fields of the spec (the ones in the table under Relations) are redacted the same way: an unreadable `owner`, `system`, `domain` or `parent` is dropped from the spec, and list fields such as `dependsOn` lose those items, so an unreadable entity is never named; ref fields at depth, such as a NotificationPolicy's `mute[].during`, are redacted where they are. Targets that are not in the catalog stay listed. Other spec fields are returned as written.
- `catalog.problems.read` (no resource) for the problems endpoint and page (`403` when denied). The entity list shows the problems badge only when it is allowed.

`metadata.access` is kept as written and served in the API (and sent in the attributes above), so a permission provider can grant read access from the entity itself; see [resource-side grants](../../permission-rbac/docs/policies.md#resource-side-grants-metadataaccess) in permission-rbac. It is visible to everyone who can read the entity.

A list request checks every matching entity and every relation target of those, not only the requested page, in sequential batches of 1000 checks (each up to 2 seconds). That is fine for a homelab-sized catalog; very large catalogs with a slow provider will list slowly.

A change to the permission provider's policies applies after the provider's own `pollInterval` (default 10 s); policies kept in this catalog also wait for this plugin's `refresh` (and the source's own interval, for catalog-source-git). Core also caches `plugin.access` answers for 10 s, so that permission lags by up to about 20 s with the defaults. Entity reads here are not cached.

Capability calls without `X-Kigumi-Identity` are system calls (core resolving users, permission-rbac reading policies) and are never filtered.

If no plugin provides `permission.v1` (core answers `404 capability_not_found`) nothing is filtered; the plugin remembers this for 10 seconds (a provider may be installed later) and for no longer than the next config push, which asks again. The same applies when `KIGUMI_CORE` is empty, with one warning at startup. Any other failure (core errors, a timeout of 2 seconds, a malformed answer) fails closed: `503 permission_unavailable` from the API and a 503 page in the UI. Entities are never shown when a check cannot be completed.

## Checking files

`POST /api/_cap/catalog.v1/check` (catalog.v1 `checkFiles`) reads up to 100 files, 1 MiB together, as `{"files": [{"name", "content"}]}`, the way a curated source would, and answers what they would load as, storing nothing: each entity's `ref`, `file` and `line`, and the `problems` with a `severity`. `error`: what the catalog would report (the rules below), a name given twice among the files, or a ref to an entity that is neither in the files nor in the catalog, from any source. `warning`: what the [entity contract](../../../kigumi/spec/catalog/README.md) says is wrong, with the schemas of `extraKindSchemas` for those kinds. The [validators](#validators) of the kinds the files hold add their problems, `error` or `warning` as each says. An entity the catalog already has from a curated source comes with `existing`, its `source` and `line`; the caller knows whether it means to update it or make a new one (`kigumi catalog validate --server --new` takes it as a clash). Synced and observed definitions yield to a curated file, so they are not `existing`.

Of an existing entity the caller may not read (`catalog.entity.read`), `existing` is empty: the check says it exists, never where or what it holds, and a ref to it counts as found. So a caller learns whether names they type exist, as a sign-up form does; listing stays filtered. A check only reads, so an API token with the catalog's `read` scope may make it, such as a CI token.

## Kinds and schema

`GET /api/_cap/catalog.v1/kinds` (catalog.v1 `listKinds`) lists the kinds the catalog loads, built-in ones first, then those of `extraKindSchemas` in config order: each kind's `ref` (`component`, `policy.rbac.kigumi`), `name`, `group` (`kigumi` for a built-in kind), whether it is `builtIn`, and its `versions`, each with its `apiVersion` and `refFields`, each with its `name`, whether it is a `list`, its `defaultKind`, `allowedKinds` (left out when any; kind refs, as `defaultKind`), `literals` (left out when none), `relation` and `inverseRelation`. A tool learns from it what kinds exist and how they relate without the catalog's config.

`GET /api/_cap/catalog.v1/schema` (`getSchema`) answers the entity contract as the catalog applies it, the schemas of `extraKindSchemas` included, as one JSON Schema, `?kind=policy.rbac.kigumi` for one kind's entities, or `?kind=policy` while one loaded group has a Policy (`404 unknown_kind` for a kind the catalog does not load, or one several groups have). `kigumi catalog schema --server <url>` prints it, for editors that should know the kinds of this kigumi.

## Problems

Bad input never stops the plugin; it is reported at `/catalog/problems` and by the `problems` operation, each with a `source`, the `line` where the YAML document starts (`0` if unknown) and a message. `source` is `<plugin>:<location>` for a document, the plugin name for a source that is unavailable, and empty for a problem of the catalog itself. Reported: what a source could not read (invalid YAML, unreadable files, a failed git fetch), unavailable sources, a document that is not a mapping, missing or unsupported `apiVersion`, missing or unknown `kind`, missing or invalid `metadata.name` and `namespace`, malformed refs, duplicate entities (the first in source order, then location order, wins; the problem names both places; a source may mark its documents with a catalog-source.v1 `precedence`, `curated` (the default), `synced` or `observed`, and then the definition of highest precedence wins and the others yield to it without a problem, so a user who signed in, listed by catalog-source-signins as `observed`, never clashes with their entity in your files) and refs to entities that do not exist (the relation is still listed).

### Validators

Plugins that own kinds check what a schema cannot by providing [`entity-validator.v1`](../../../kigumi/spec/capabilities/entity-validator.v1/openapi.yml), as a Kubernetes validating admission webhook does, but without ever refusing an entity. After each load, and every minute for what changes in the validators' own state, the catalog sends each one the entities of the kinds it names and reports what it answers as problems of those entities, at their file and line: `<ref>: <field>: <message> (<validator>)`, starting `warning: ` for a warning. A validator that cannot be asked is a problem of its own, and its last answer is dropped; one core still lists as starting is asked again a few seconds later instead. The problems of an entity that is gone go with it straight away. Checking files asks the validators as well, in mode `check`, with each problem's own severity; a validator that cannot be asked there, starting or not, is an `error`, since what it would have said is unknown.
