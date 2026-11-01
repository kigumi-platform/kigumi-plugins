# catalog-fs

Software catalog for [kigumi](https://github.com/kigumi/kigumi), read from YAML files in a directory. It provides the `catalog.v1` capability (components, APIs, resources, systems, domains, groups and users) and serves a small read-only web UI at its mount, `/catalog`.

It reads Backstage-style `catalog-info.yaml` files, so existing files work unchanged. Keep the files in git next to your code or in one catalog repository, and point `root` at the checkout.

## File format

Any file matching `include` may hold several YAML documents separated by `---`. Empty documents are skipped.

Accepted `apiVersion`: `kigumi/v1`, `backstage.io/v1alpha1`, `backstage.io/v1beta1`. Kinds: `Component`, `API`, `Resource`, `System`, `Domain`, `Group`, `User` (case-insensitive in the file, canonical in the output).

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

- `GET entities?kind=&namespace=&owner=&label=k=v&annotation=k=v&email=&q=&limit=&offset=` returns `{"items": [...], "total": n}`. Filters combine with AND. `kind` is case-insensitive. `owner` takes a full or short group ref. `label` can repeat. `email=<address>` matches `spec.profile.email` case-insensitively (User and Group entities). `annotation=<key>=<value>` matches `metadata.annotations` exactly, splitting on the first `=` after the key; it can repeat, and a value without `=` gives `400 bad_filter`. Core can use these two to find a person's `User` entity by email or by an annotation such as `github.com/user-login`. `q` matches name, title and description, case-insensitively. `limit` defaults to 100 and is at most 1000; a bad `limit`, `offset`, `owner` or `label` gives `400`. Items are sorted by kind, namespace, name.
- `GET entities/{kind}/{namespace}/{name}` returns the entity, or `404 entity_not_found`.
- `GET problems` returns `{"items": [{"source", "line", "message"}]}`.

Errors look like `{"error": {"code": "...", "message": "..."}}`.

## UI

Server-rendered HTML with no JavaScript. Links are built from `X-Forwarded-Prefix` (fallback `/catalog`).

- `/catalog/` lists entities. Filter by kind with the links on top (`?kind=Component`) and search with the box (`?q=`).
- `/catalog/<kind>/<namespace>/<name>` shows an entity: metadata, spec as YAML and relations as links.
- `/catalog/problems` lists problems.

The header shows the signed-in user, read from the `X-Kigumi-Identity` token for display only (nothing is decided from it), or `guest`.

## Problems

Bad input never stops the plugin; it is reported at `/catalog/problems` and by the `problems` operation, each with the file (`source`, relative to `root`), the `line` where the YAML document starts (`0` if unknown) and a message. Reported: invalid YAML, a document that is not a mapping, missing or unsupported `apiVersion`, missing or unknown `kind`, missing or invalid `metadata.name` and `namespace`, malformed refs, duplicate entities (the first file in path order wins) and refs to entities that do not exist (the relation is still listed).

## Build and test

```sh
make build   # bin/catalog-fs
make test    # go vet and go test
```

Dependencies: Go standard library and `gopkg.in/yaml.v3`.
