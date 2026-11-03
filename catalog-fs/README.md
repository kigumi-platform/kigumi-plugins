# catalog-fs

Software catalog for [kigumi](https://github.com/kigumi/kigumi), read from YAML files in a directory. It provides the `catalog.v1` capability (components, APIs, resources, systems, domains, groups and users) and serves a small read-only web UI at its mount, `/catalog`.

Pages use the kigumi shell when `ui-shell` is installed.

It reads Backstage-style `catalog-info.yaml` files, so existing files work unchanged. Keep the files in git next to your code or in one catalog repository, and point `root` at the checkout.

## File format

Any file matching `include` may hold several YAML documents separated by `---`. Empty documents are skipped.

Accepted `apiVersion`: `kigumi/v1`, `backstage.io/v1alpha1`, `backstage.io/v1beta1`. Kinds: `Component`, `API`, `Resource`, `System`, `Domain`, `Group`, `User` (case-insensitive in the file, canonical in the output). [docs/kinds.md](docs/kinds.md) describes each kind, its spec fields and the usual `type` and `lifecycle` values, with an example.

```yaml
apiVersion: backstage.io/v1alpha1
kind: Component
metadata:
  name: payments
  title: Payments
  description: Card payments service
  labels: {tier: gold}
  tags: [go]
spec:
  type: service
  lifecycle: production
  owner: team-a            # short form of group:default/team-a
  system: shop
  dependsOn: [ledger, resource:default/postgres]
  providesApis: [payments-api]
---
apiVersion: kigumi/v1
kind: Group
metadata:
  name: team-a
spec:
  type: team
  profile: {displayName: Team A}
  parent: engineering
---
apiVersion: kigumi/v1
kind: User
metadata:
  name: alice
spec:
  profile:
    displayName: Alice Example
    email: alice@example.com
  memberOf: [team-a]
```

`metadata.name` is required and must match `^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$`. A name with capital letters is lowercased and reported as a problem. `metadata.namespace` defaults to `default`.

### Entity refs

Refs are `kind:namespace/name` with a lowercase kind, for example `user:default/alice`. In YAML you may write short forms, where the field implies the kind: `name`, `namespace/name` or `kind:name`. The API always returns full refs.

| Field | Implied kind |
|---|---|
| `owner` | group |
| `system` | system |
| `domain` | domain |
| `dependsOn` | component |
| `providesApis`, `consumesApis` | api |
| `memberOf` | group |
| `members` | user |
| `parent` | group |

`owner` applies to Component, API, Resource, System and Domain; `system` to Component, API and Resource; `domain` to System; `dependsOn` to Component and Resource; `providesApis` and `consumesApis` to Component; `memberOf` to User; `members` and `parent` to Group.

### Relations

Relations are computed from the spec fields, in both directions, and listed on each entity as `{type, targetRef}` sorted by type then target.

| Spec field | Relation | Inverse |
|---|---|---|
| `owner` | `ownedBy` | `ownerOf` |
| `system`, `System.domain` | `partOf` | `hasPart` |
| `dependsOn` | `dependsOn` | `dependencyOf` |
| `providesApis` | `providesApi` | `apiProvidedBy` |
| `consumesApis` | `consumesApi` | `apiConsumedBy` |
| `User.memberOf`, `Group.members` | `memberOf` / `hasMember` | the other one |
| `Group.parent` | `childOf` | `parentOf` |

Declaring a membership on both the user and the group gives one relation each way, not two.

## Configuration

Set in `kigumi.yml` under the plugin's `config`.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `root` | string, required | | Directory to read. A relative path resolves against the plugin's working directory, so use an absolute path. |
| `include` | array of globs | `["**/*.yaml", "**/*.yml"]` | Patterns relative to `root`. `**` matches any number of directories, including none. Other segments use `*`, `?` and `[...]`. |
| `pollInterval` | string (Go duration) | `5s` | How often to check for changes. Minimum `1s`. |
| `extraKinds` | array of kind names | `[]` | Extra kinds to load, each matching `^[A-Z][A-Za-z0-9]*$` (for example `Role`, `RoleBinding`, `Policy`). They are served like any other entity but get no kind-specific validation and no relations. Their refs use the lowercased kind (`rolebinding:kigumi-system/dev-editors`), and the `kind` filter is case-insensitive. |

Hidden directories (names starting with `.`) are skipped.

```yaml
apiVersion: kigumi/v1

plugins:
  - name: catalog-fs
    run: ./kigumi-plugins/catalog-fs/bin/catalog-fs
    config:
      root: /srv/catalog
      include: ["**/catalog-info.yaml", "people/*.yaml"]
      pollInterval: 10s
```

Every `pollInterval` the plugin compares the path, size and modification time of the matched files. If anything changed it builds a complete new index and swaps it in at once, so readers never see a half-loaded catalog. If `root` does not exist, the plugin stays unhealthy (`503`), reports a `root not found` problem and recovers on its own when the directory appears.

The plugin declares `runtime.localFs`, so it must run as a managed child (or on a host that shares the catalog directory).

## Using it for sign-in

With a catalog installed, profile and group membership can come from `User` and `Group` entities while the auth plugin only handles credentials. In `kigumi.yml`:

```yaml
auth:
  users: catalog

plugins:
  - name: auth-basic
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
  - name: catalog-fs
    run: ./kigumi-plugins/catalog-fs/bin/catalog-fs
    config:
      root: /srv/catalog
```

Core resolves the user that `auth-basic` returns (for example `alice`, which is `user:default/alice`) against the catalog. Add a `User` entity named after the login and list its groups in `memberOf`.

## API (`catalog.v1`)

Served under `/_kigumi/cap/catalog.v1/`; core calls it for other plugins and browsers.

- `GET entities?kind=&namespace=&owner=&type=&lifecycle=&tag=&label=k=v&annotation=k=v&email=&q=&limit=&offset=` returns `{"items": [...], "total": n}`. Filters combine with AND. `kind` is case-insensitive. `owner` takes a full or short group ref; an owner the caller may not read matches nothing. `type` and `lifecycle` match `spec.type` and `spec.lifecycle` exactly but case-insensitively; `tag` is one of `metadata.tags`, exactly. `label` can repeat. `email=<address>` matches `spec.profile.email` case-insensitively (User and Group entities). `annotation=<key>=<value>` matches `metadata.annotations` exactly, splitting on the first `=` after the key; it can repeat, and a value without `=` gives `400 bad_filter`. Core can use these two to find a person's `User` entity by email or by an annotation such as `github.com/user-login`. `q` matches name, title and description, case-insensitively. `limit` defaults to 100 and is at most 1000; a bad `limit`, `offset`, `owner` or `label` gives `400`. Items are sorted by kind, namespace, name.
- `GET entities/{kind}/{namespace}/{name}` returns the entity, or `404 entity_not_found`.
- `GET problems` returns `{"items": [{"source", "line", "message"}]}`.

Errors look like `{"error": {"code": "...", "message": "..."}}`.

## Permissions

The plugin lists `permission.v1` under `optional` in its manifest and needs `KIGUMI_CORE` (set by core) to use it. For every UI request, and every API call that carries `X-Kigumi-Identity`, it asks the permission provider through core (`POST /_kigumi/cap/permission.v1/authorize`, forwarding the identity unchanged):

- `catalog.entity.read` on resource type `catalog-entity`, ref = the entity ref, attributes = the full entity JSON, one check per entity, in chunks of 1000. The entities list hides unreadable entities, and `total` and paging (`offset`, `limit`) apply to the readable matches. A single entity that is not readable is `404 entity_not_found`, the same as a missing one. The UI list, filter options and counts, and detail pages follow the same rule. For a get with an identity, a ref that does not exist is also put to the provider (one `catalog.entity.read` check on the ref, without attributes, answer ignored), so a provider outage gives `503` for missing and existing refs alike instead of revealing which exist.
- Relations never reveal unreadable entities: in the same batch the plugin also checks `catalog.entity.read` on every relation target that exists in the catalog (attributes = that target's full entity), and leaves out relations to targets the user may not read, in API responses and as rows or links in the UI. The ref fields of the spec (the ones in the table under Relations) are redacted the same way: an unreadable `owner`, `system`, `domain` or `parent` is dropped from the spec, and list fields such as `dependsOn` lose those items, so an unreadable entity is never named. Targets that are not in the catalog stay listed. Other spec fields are returned as written.
- `catalog.problems.read` (no resource) for the problems endpoint and page (`403` when denied). The entity list shows the problems badge only when it is allowed.

`metadata.access` is kept as written and served in the API (and sent in the attributes above), so a permission provider can grant read access from the entity itself; see the permission-rbac README. It is visible to everyone who can read the entity.

A list request checks every matching entity and every relation target of those, not only the requested page, in sequential batches of 1000 checks (each up to 2 seconds). That is fine for a homelab-sized catalog; very large catalogs with a slow provider will list slowly.

A change to the permission provider's policies applies after the provider's own `pollInterval` (default 10 s); policies kept in this catalog also wait for this plugin's `pollInterval`. Core also caches `plugin.access` answers for 10 s, so that permission lags by up to about 20 s with the defaults. Entity reads here are not cached.

Capability calls without `X-Kigumi-Identity` are system calls (core resolving users, permission-rbac reading policies) and are never filtered.

If no plugin provides `permission.v1` (core answers `404 capability_not_found`) nothing is filtered; the plugin remembers this for 10 seconds (a provider may be installed later) and for no longer than the next config push, which asks again. The same applies when `KIGUMI_CORE` is empty, with one warning at startup. Any other failure (core errors, a timeout of 2 seconds, a malformed answer) fails closed: `503 permission_unavailable` from the API and a 503 page in the UI. Entities are never shown when a check cannot be completed.

## UI

Server-rendered HTML with no JavaScript of its own (the ui-shell plugin, when present, adds the frame and the copy buttons). Links are built from `X-Forwarded-Prefix` (fallback `/catalog`).

- `/catalog/` lists entities, 50 a page (`?page=2`; Previous and Next links keep the filters and search). A filter panel beside the table (a collapsed "Filters" block above it on narrow screens) narrows the list by kind, type, owner, lifecycle, tag and, when entities span more than one namespace, namespace (`?kind=Component&type=service&owner=group:default/dev&lifecycle=production&tag=java&namespace=default`, matched like the API's filters; an owner that is not a valid ref matches nothing). Each dropdown counts the readable entities per value, within the chosen kind (Kind counts all readable entities), and offers only owners the user may read; a dropdown with no values is left out. With the ui-shell a change applies at once (`data-k-autosubmit`); without JavaScript, Apply. The box above the table searches (`?q=`) within the filters; "Clear filters" keeps the search.
- `/catalog/<kind>/<namespace>/<name>` shows an entity: metadata, spec as YAML and relations as links. Tabs lead to its relations graph and dependencies. The `⋮` menu by the title views the source, downloads it or copies the entity ref.
- `/catalog/<kind>/<namespace>/<name>/relations` draws the entity and its neighbours as a graph, one relation deep or two with `?depth=2`. Each node is coloured by kind (Component blue, API violet, Resource orange, System green, Domain cyan, Group pink, User amber, any other kind grey) and shows its `spec.type`; one arrow joins each node to the one it was reached from, labelled with the relation between them in its forward form (`ownedBy` for an `ownedBy`/`ownerOf` pair). Click a node to explore from it. Refs that are not in the catalog show dashed; past 40 entities the rest are counted, not drawn.
- `/catalog/<kind>/<namespace>/<name>/dependencies` lists what the entity depends on, what depends on it, and the APIs it provides and consumes (or, for an API, its providers and consumers), with kind, type, lifecycle and owner.
- `/catalog/<kind>/<namespace>/<name>/source` shows the whole entity as the API returns it (relations included, redacted like the API), as YAML or with `?format=json` as JSON. Add `raw=1` for the bare document (`application/yaml` or `application/json`).
- `/catalog/problems` lists problems. When there are any and the user may read them, the entity list shows their count as a badge by its title, linking here.

The header shows the signed-in user, read from the `X-Kigumi-Identity` token for display only (nothing is decided from it), or `guest`.

## Problems

Bad input never stops the plugin; it is reported at `/catalog/problems` and by the `problems` operation, each with the file (`source`, relative to `root`), the `line` where the YAML document starts (`0` if unknown) and a message. Reported: invalid YAML, a document that is not a mapping, missing or unsupported `apiVersion`, missing or unknown `kind`, missing or invalid `metadata.name` and `namespace`, malformed refs, duplicate entities (the first file in path order wins) and refs to entities that do not exist (the relation is still listed).

## Example

`examples/catalog/` is a small catalog: groups `admins` and `dev`, users
`alice` and `bob`, system `billing` with components `payments` (with a
`metadata.access` grant) and `ledger` (`tier: restricted`), and in
`kigumi-system/` the Role, RoleBinding and Policy entities that the
permission-rbac catalog source reads. Load it with
`extraKinds: [Role, RoleBinding, Policy]`; without those kinds the policy files
show up as problems. A test keeps it loading cleanly. `../examples/demo` runs
it with auth-basic and permission-rbac.

## Build and test

```sh
make build   # bin/catalog-fs
make test    # go vet and go test
```

Dependencies: Go standard library and `gopkg.in/yaml.v3`.
