# Entity kinds

The catalog loads nine kinds: the seven Backstage uses, `Workflow` and `Documentation`. This page says what each is for, which `spec` fields mean something, and gives an example. For the file format, refs and relations in general, see the [README](file-format.md).

The contract for every kind is kigumi's entity schema, [`spec/catalog`](../../../kigumi/spec/catalog) in the kigumi repository: `entity.yml` for what every kind shares and `kinds/<kind>.yml` for each kind's `spec`. The catalog checks the fields that refer to other entities: each must be a ref (a string) or a list of refs, as the tables below say. Every other `spec` field is kept as written, so the `type` and `lifecycle` values listed here are conventions, not a fixed set. Using the common ones keeps catalogs comparable and makes the kind filter and graph easier to read.

Every kind takes the same `metadata`: `name` (required), `namespace` (default `default`), `title`, `description`, `labels`, `annotations`, `tags` and `links`. Pages show the title, followed by the name in brackets when the two differ by more than letter case.

`links` are links to what is outside the catalog, such as the entity's repository, a dashboard or a chat channel, in Backstage's shape:

```yaml
metadata:
  links:
    - url: https://github.com/acme/payments   # required: http or https, no user name or password
      title: Source                           # optional, at most 200 characters; the URL's host when left out
      icon: git-branch                        # optional: a kigumi icon; link when left out
      type: repo                              # optional, at most 64 characters: what the link is
```

The Overview's Links card lists them in order, each with its icon, title and the host it goes to, and opens them in a new tab. `icon` is one of `link`, `home`, `list`, `shield`, `users`, `user`, `settings`, `box`, `book`, `code`, `database`, `git-branch`, `rocket`, `chart`, `key`, `lock`, `search`, `server`, `cloud`, `file` and `layers`; pages load no icons from other sites. An entity has at most 50 links. A link without a usable URL is left out, an unknown icon shows as `link` and a title that is too long is cut, each with a problem on the entity, which still loads.

| Kind | What it is | Colour in the UI |
|---|---|---|
| [Component](#component) | A piece of software you build and run | blue |
| [API](#api) | An interface a component offers to others | violet |
| [Resource](#resource) | Infrastructure a component needs at run time | orange |
| [System](#system) | A group of components, APIs and resources that work together | green |
| [Domain](#domain) | A business area that groups systems | cyan |
| [Group](#group) | A team or other unit of people | pink |
| [User](#user) | A person | amber |
| [Workflow](#workflow) | Something people can start: a form, then a run | indigo |
| [Documentation](#documentation) | A set of documentation pages | lime |

Any other kind loaded through `extraKinds` (such as the permission-rbac `Role`, `RoleBinding` and `Policy`) is shown in grey and gets no relations.

## Component

Software that is built, deployed and owned: a service, a website, a library.

| Field | Ref to | Notes |
|---|---|---|
| `type` | | `service`, `website`, `library`; also seen: `worker`, `cli`, `job` |
| `lifecycle` | | `experimental`, `production`, `deprecated` |
| `owner` | Group (or User) | Who is responsible for it. |
| `system` | System | The system it belongs to. |
| `dependsOn` | list of Components or Resources | Default kind `component`; write `resource:name` for a resource. |
| `providesApis` | list of APIs | APIs it serves. |
| `consumesApis` | list of APIs | APIs it calls. |

```yaml
apiVersion: kigumi/v1
kind: Component
metadata:
  name: payments
  title: Payments Service
  description: Card payment service
spec:
  type: service
  lifecycle: production
  owner: dev
  system: billing
  dependsOn: [ledger, resource:payments-db]
  providesApis: [payments-api]
  consumesApis: [ledger-api]
```

## API

A boundary between components: what one offers and others call. Link it from both sides with `providesApis` and `consumesApis` on the components.

| Field | Ref to | Notes |
|---|---|---|
| `type` | | `openapi`, `asyncapi`, `graphql`, `grpc` |
| `lifecycle` | | as for Component |
| `owner` | Group (or User) | |
| `system` | System | |
| `definition` | | The spec document, inline. Backstage requires it; the catalog keeps it but does not need it. |

```yaml
apiVersion: kigumi/v1
kind: API
metadata: {name: payments-api, description: Take and refund card payments}
spec:
  type: openapi
  lifecycle: production
  owner: dev
  system: billing
```

## Resource

Something a component needs to run but you do not build: a database, a bucket, a queue, a cluster.

| Field | Ref to | Notes |
|---|---|---|
| `type` | | `database`, `s3-bucket`, `queue`, `cluster` |
| `owner` | Group (or User) | |
| `system` | System | |
| `dependsOn` | list of Components or Resources | For example a database on a cluster. |

```yaml
apiVersion: kigumi/v1
kind: Resource
metadata: {name: payments-db, description: Payments PostgreSQL database}
spec:
  type: database
  owner: dev
  system: billing
```

## System

A set of components, APIs and resources that together provide one capability. Members point at it with `system`; it does not list them.

| Field | Ref to | Notes |
|---|---|---|
| `owner` | Group (or User) | |
| `domain` | Domain | The domain it belongs to. |

```yaml
apiVersion: kigumi/v1
kind: System
metadata: {name: billing, description: Everything that takes money}
spec:
  owner: dev
  domain: commerce
```

## Domain

A business area that groups related systems. Systems point at it with `domain`.

| Field | Ref to | Notes |
|---|---|---|
| `owner` | Group (or User) | |

```yaml
apiVersion: kigumi/v1
kind: Domain
metadata: {name: commerce, description: Selling things online}
spec:
  owner: dev
```

## Workflow

Something people can start from the [`workflows`](../../workflows/README.md) plugin: a form, then a run in a workflow engine. The form's fields come from the engine; `steps` only arranges them into pages.

| Field | Ref to | Notes |
|---|---|---|
| `type` | | A short ID, such as `cicd`; the [Workflows page](../../workflows/README.md) groups by it. |
| `owner` | Group (or User) | |
| `engine` | | The plugin that runs it, a `workflow.v1` provider. |
| `workflow` | | Its name in the engine. |
| `targets` | | The entities it can be started from, in their [Workflows tab](../../workflows/README.md#workflows-on-entity-pages). |
| `prefill` | | Form fields filled from that entity. |
| `labels` | | Labels for its runs, if the engine takes them. See [`workflow-dagu`](../../workflow-dagu/README.md#run-labels). |
| `steps` | | Pages of the form, each with a `title` and its `fields`. Without it, one page. Fields in no step go on a last page. |

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata: {name: new-service, title: Create a service}
spec:
  type: scaffold
  owner: dev
  engine: workflow-dagu
  workflow: create-service
  steps:
    - {title: Service, fields: [NAME, LANGUAGE]}
    - {title: Deploy, fields: [ENV, REPLICAS]}
```

## Documentation

A set of documentation pages: a guide, a runbook, a team handbook, decision records. The pages stay where they are written, in a repository or a folder; the entity says where they are and what they document.

| Field | Ref to | Notes |
|---|---|---|
| `type` | | `guide`, `runbook`, `reference`, `adr` |
| `lifecycle` | | As for components. |
| `owner` | Group (or User) | Who keeps it up to date. |
| `source` | | Where the pages are, such as `git:https://github.com/my-org/payments#docs` or `fs:handbook/payments`. |
| `documents` | list of any entities | What it is about. Default kind `component`; write `system:shop` for others. Without it, the documentation is general, about no entity in particular. |

```yaml
apiVersion: kigumi/v1
kind: Documentation
metadata: {name: receipts-runbook, title: Receipts runbook}
spec:
  type: runbook
  owner: dev
  source: fs:handbook/receipts
  documents: [receipts, receipts-dev]
```

## Group

A team, department or any other set of people. Groups nest with `parent`; membership can be declared on the group (`members`), on the user (`memberOf`) or both.

| Field | Ref to | Notes |
|---|---|---|
| `type` | | `team`, `department`, `organization` |
| `profile` | | `displayName`, `email`, `picture` |
| `parent` | Group | The group it is part of. |
| `members` | list of Users | |

Backstage's `children` is not read: the child side comes from `parent`.

```yaml
apiVersion: kigumi/v1
kind: Group
metadata: {name: dev, description: Product developers}
spec:
  type: team
  profile: {displayName: Dev}
  parent: engineering
```

## User

A person. With `auth.users: catalog` in `kigumi.yml`, core looks up the User for the signed-in user's ref (for auth-basic, `user:default/<login name>`) and takes their groups from `memberOf` relations and their name and email from `profile`.

| Field | Ref to | Notes |
|---|---|---|
| `profile` | | `displayName`, `email`, `picture`; the API's `email` filter matches `profile.email` |
| `memberOf` | list of Groups | |

```yaml
apiVersion: kigumi/v1
kind: User
metadata: {name: alice}
spec:
  profile: {displayName: Alice, email: alice@example.com}
  memberOf: [admins]
```
