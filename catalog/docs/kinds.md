# Entity kinds

The catalog loads fourteen kinds: the seven Backstage uses, `Instance`, `Environment`, `ServiceAccount`, `Workflow`, `Documentation`, `Schedule` and `Repository`. This page says what each is for, which `spec` fields mean something, and gives an example. For the file format, refs and relations in general, see the [README](file-format.md).

The contract for every kind is kigumi's entity schema, [`spec/catalog`](../../../kigumi/spec/catalog) in the kigumi repository: `entity.yml` for what every kind shares and `kinds/<kind>.yml` for each kind's `spec`. The catalog checks the fields that refer to other entities: each must be a ref (a string) or a list of refs to the kinds the tables below name, the first being the kind of a ref that names none. A ref to another kind is left out, with a problem. Every other `spec` field is kept as written, so the `type` and `lifecycle` values listed here are conventions, not a fixed set. Using the common ones keeps catalogs comparable and makes the kind filter and graph easier to read.

Every kind takes the same `metadata`. Pages show the title, followed by the name in brackets when the two differ by more than letter case.

<!-- fields: metadata -->
| Field | Type | Description |
|---|---|---|
| `name` | name | Lowercase letters, digits, '.', '_' and '-', 1-64 characters, starting and ending with a letter or digit. Required. |
| `namespace` | name | Its namespace; `default` when left out. |
| `title` | text | The name to show; pages add the name when the two differ by more than letter case. |
| `description` | text | What it is, in a sentence or two. |
| `labels` | mapping of text | Values to select and filter by, such as `env: prod`. |
| `annotations` | mapping of text | Text values. Keys starting with `kigumi/` are kigumi's own, each with the meaning its schema gives it. |
| `tags` | list of text | Words to find it by. |
| `links` | list of links | Links to what is outside the catalog, such as the repository or a dashboard, in order. |
| `access` | any | Permissions the entity grants itself, kept as written for the `permission.v1` provider to read. permission-rbac reads a list of `{role, permissions}`. |
<!-- /fields -->

The `kigumi/` annotations kigumi gives a meaning are in the [entity reference](../../../kigumi/docs/catalog-entities.md#annotations).

`links` are links to what is outside the catalog, such as the entity's repository, a dashboard or a chat channel, in Backstage's shape:

```yaml
metadata:
  links:
    - url: https://github.com/acme/payments   # required: http or https, no user name or password
      title: Source                           # optional, at most 200 characters; the URL's host when left out
      icon: git-branch                        # optional: a kigumi icon; link when left out
      type: repo                              # optional, at most 64 characters: what the link is
```

The Overview's Links card lists them in order, each with its icon, title and the host it goes to, and opens them in a new tab. `icon` is one of `link`, `home`, `list`, `shield`, `users`, `user`, `settings`, `box`, `book`, `code`, `database`, `git-branch`, `rocket`, `chart`, `key`, `lock`, `search`, `server`, `cloud`, `file`, `layers`, `bell` and `calendar`; pages load no icons from other sites. An entity has at most 50 links. A link without a usable URL is left out, an unknown icon shows as `link` and a title that is too long is cut, each with a problem on the entity, which still loads.

| Kind | What it is |
|---|---|
| [Component](#component) | A piece of software you build and run |
| [Instance](#instance) | A component or resource as it runs in one environment |
| [API](#api) | An interface a component offers to others |
| [Resource](#resource) | Infrastructure a component needs at run time |
| [Environment](#environment) | A place software runs, such as production in Europe |
| [System](#system) | A group of components, APIs and resources that work together |
| [Domain](#domain) | A business area that groups systems |
| [Group](#group) | A team or other unit of people |
| [User](#user) | A person |
| [ServiceAccount](#serviceaccount) | A non-human identity a team owns, such as a CI pipeline |
| [Workflow](#workflow) | Something people can start: a form, then a run |
| [Documentation](#documentation) | A set of documentation pages |
| [Schedule](#schedule) | When something applies, such as business hours or a change freeze |
| [Repository](#repository) | Where code, configuration, images or charts are kept |

Any other kind, loaded through `extraKindSchemas`, is a group's, such as permission-rbac's `Role`, `RoleBinding` and `Policy` in `rbac.kigumi` (`apiVersion: rbac.kigumi/v1`), and is drawn in grey, its kind named with its group where the list offers kinds. Its refs and pages name it with the group, `policy.rbac.kigumi:kigumi-system/guard`; a file, a URL or the kind filter may leave the group out while one loaded group has the kind. Its `spec` is kept as written, unless the kind's schema declares ref fields: those hold full refs once loaded and make relations, as a built-in kind's do, and any ref may name the kind. Entity page layouts, pickers and extensions select kinds by kind ref exactly: `component` is the built-in kind only, `policy.rbac.kigumi` permission-rbac's, so installing another group's kind never changes what they select. A kind's schema serves `extraKindSchemas`, `kigumi catalog validate --extra-kind-schemas` and editors alike (see [other kinds](../../../kigumi/docs/catalog-entities.md#other-kinds)).

## Component

Software that is built, deployed and owned: a service, a website, a library. A part of one, such as a worker of a service, names it with `subcomponentOf`, as in Backstage; the component's **Contains** tab then lists its subcomponents. A component with none has no Contains tab, and one whose subcomponents the user may not read shows none either.

<!-- fields: Component -->
| Field | Type | Description |
|---|---|---|
| `type` | text | What it is, by convention, not from a fixed set. Such as `service`, `website`, `library`, `worker`, `cli`, `job`. |
| `lifecycle` | text | Where it is in its life, by convention, not from a fixed set. Such as `experimental`, `production`, `deprecated`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `environment` | ref (`environment`) | The environment it runs in, when it runs in one only. One that runs in several has an Instance in each, which names its environment, and leaves this out. |
| `system` | ref (`system`) | The system it belongs to. |
| `subcomponentOf` | ref (`component`) | The component it is part of, as in Backstage, such as a worker of a service. It names its own system: it is not taken from the parent. |
| `dependsOn` | list of refs (`component` or `resource`) | Components or resources it needs; write `resource:<name>` for a resource. |
| `providesApis` | list of refs (`api`) | APIs it serves. |
| `consumesApis` | list of refs (`api`) | APIs it calls. |
| `repositories` | list of mappings | The repositories it is kept in, each with the folder that holds it in a repository that holds more, such as a monorepo. |
<!-- /fields -->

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
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: payments-worker, description: Retries failed card payments}
spec:
  type: worker
  lifecycle: production
  owner: dev
  system: billing
  subcomponentOf: payments
```

## Instance

A component or resource as it runs in one environment, such as payments in production. The component holds what is true everywhere: its owner, system, APIs and docs. The instance holds what differs by environment: where it runs, what it depends on there, and the annotations that find it in deploy tools. Deploys, runs and status are about instances, so each is "this component in that environment" for them all.

<!-- fields: Instance -->
| Field | Type | Description |
|---|---|---|
| `type` | text | What it is, as a component's or resource's type: `service`, `database`. Left out, the type of what it is an instance of, which it is unless it differs. Not how or where it runs, such as a cluster or a function: that is not a type. Such as `service`, `website`, `worker`, `database`. |
| `instanceOf` | ref (`component` or `resource`) | The component or resource it is one deployment of; write `resource:<name>` for a resource. Required. |
| `environment` | ref (`environment`) | The environment it runs in. One instance of a component in each. Required. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`), when not the owner of what it is an instance of, which it is otherwise. |
| `dependsOn` | list of refs (`instance`, `component` or `resource`) | What it needs in its environment: other instances, or components and resources that have none; write `resource:<name>` for a resource. |
| `repositories` | list of mappings | The repositories its configuration for its environment is kept in, such as a folder of a GitOps repository. |
<!-- /fields -->

- **Inside what it is an instance of.** `instanceOf` is containment, like `system`: an instance of payments is within payments, its system and its domain, so a selector's `within`, a policy's `within()` and a boundary rule cover every instance as they cover the component, with no rule of their own.
- **Type and owner from the component.** An instance that names no `type` or `owner` has its component's (or resource's), which the catalog fills in, so a selector's `types: [service]`, policies and the closed catalog see them; its page says where each came from. `type` means what it is, as a component's does, never how it runs. Name either only where it differs, such as an on-call team that answers for production.
- **Before defaults.** The catalog fills in what instances take from their components, as defaults fill those in, before it asks the defaults providers about the instances, so a DefaultRule sees an instance as it will be: a rule that labels each entity with its owner's team labels instances too. What an instance takes comes first: a default never covers it.
- **One per environment.** Two instances of one component in one environment are an error on each: a deploy, a run or a status would not know which is meant. Regions are separate environments.
- **Environment in one place.** A component or resource with instances leaves `environment` out: one that names it anyway is an error, since its tier could contradict theirs. One that runs in one environment only may name it and have no instances.
- **Depends on instances.** An instance's `dependsOn` names other instances, payments in production on the ledger in production, or components and resources that have none, such as a shared service.

Name instances `<component>-<environment>` by convention; a ValidationRule can hold a team to it.

```yaml
apiVersion: kigumi/v1
kind: Component
metadata: {name: receipts}
spec: {type: service, owner: dev, system: billing}
---
apiVersion: kigumi/v1
kind: Instance
metadata: {name: receipts-prod}
spec:
  instanceOf: receipts
  environment: kigumi-system/prod
  dependsOn: [receipts-db-prod]
---
apiVersion: kigumi/v1
kind: Instance
metadata: {name: receipts-dev}
spec:
  instanceOf: receipts
  environment: kigumi-system/dev
  dependsOn: [receipts-db-dev]
```

## API

A boundary between components: what one offers and others call. Link it from both sides with `providesApis` and `consumesApis` on the components.

<!-- fields: API -->
| Field | Type | Description |
|---|---|---|
| `type` | text | What it is, by convention, not from a fixed set. Such as `openapi`, `asyncapi`, `graphql`, `grpc`. |
| `lifecycle` | text | Where it is in its life, by convention, not from a fixed set. Such as `experimental`, `production`, `deprecated`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `system` | ref (`system`) | The system it belongs to. |
| `definition` | text or mapping | The API's definition, such as an OpenAPI document, inline as text or as a mapping. |
| `repositories` | list of mappings | The repositories its definition is kept in, each with the folder that holds it in a repository that holds more. |
<!-- /fields -->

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

<!-- fields: Resource -->
| Field | Type | Description |
|---|---|---|
| `type` | text | What it is, by convention, not from a fixed set. Such as `database`, `s3-bucket`, `queue`, `cluster`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `environment` | ref (`environment`) | The environment it runs in, when it runs in one only. One that runs in several has an Instance in each, which names its environment, and leaves this out. |
| `system` | ref (`system`) | The system it belongs to. |
| `dependsOn` | list of refs (`component` or `resource`) | Components or resources it needs, such as the cluster a database runs on. |
| `repositories` | list of mappings | The repositories its definition is kept in, such as its infrastructure code, each with the folder that holds it in a repository that holds more. |
<!-- /fields -->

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

A large system is made of subsystems: systems that name it with `subsystemOf`, each with its own owner, such as the payments engine, ledger and statements of a core banking system, run by different teams. A system's **Contains** tab lists its subsystems, then its components, APIs and resources. Domains and systems nest apart, for different things: a subdomain is a smaller business area, a subsystem a technical part of one system. A subsystem names its own `owner` and `domain`, which need not be its parent's: nothing is taken from it.

<!-- fields: System -->
| Field | Type | Description |
|---|---|---|
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `domain` | ref (`domain`) | The domain it belongs to. |
| `subsystemOf` | ref (`system`) | The system it is part of, such as a payments engine of a core banking system. It names its own owner and domain: neither is taken from the parent. |
| `repositories` | list of mappings | The repositories the whole system is kept in, each with the folder that holds it in a repository that holds more. |
<!-- /fields -->

```yaml
apiVersion: kigumi/v1
kind: System
metadata: {name: billing, description: Everything that takes money}
spec:
  owner: dev
  domain: commerce
---
apiVersion: kigumi/v1
kind: System
metadata: {name: payment-processing, description: Taking and refunding card payments}
spec:
  owner: dev
  domain: commerce
  subsystemOf: billing
```

## Domain

A business area that groups related systems. Systems point at it with `domain`. Domains nest with `subdomainOf`, as in Backstage: the subdomain names the domain it is part of, so a division, its domains and their systems form one tree. A domain's **Contains** tab lists its subdomains, then its systems.

<!-- fields: Domain -->
| Field | Type | Description |
|---|---|---|
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `subdomainOf` | ref (`domain`) | The domain it is part of. |
<!-- /fields -->

```yaml
apiVersion: kigumi/v1
kind: Domain
metadata: {name: commerce, description: Selling things online}
spec:
  owner: dev
---
apiVersion: kigumi/v1
kind: Domain
metadata: {name: checkout, description: Carts, payment and orders}
spec:
  owner: checkout
  subdomainOf: commerce
```

Nothing can be inside itself: a loop of `subdomainOf`, a group's `parent` or any other containment (`partOf` or `childOf`), such as two domains that are each other's subdomain, is an error on each entity of the loop, naming the whole loop. The entities still load, and what reads the hierarchy stops going round.

## Workflow

Something people can start from the [`workflows`](../../workflows/README.md) plugin: a form, then a run in a workflow engine. The form's fields come from the engine; `steps` only arranges them into pages.

<!-- fields: Workflow -->
| Field | Type | Description |
|---|---|---|
| `type` | text | A short id the Workflows page groups by, such as `cicd` or `scaffold`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). |
| `engine` | text | The plugin that runs it, a `workflow.v1` provider, by its name in `kigumi.yml`. Required. |
| `workflow` | text | Its name in the engine, such as a Dagu DAG. Required. |
| `targets` | list of selectors | The entities it can be started from, in their Workflows tab, each an entity selector (see Entity selectors); an entity any of them selects has the workflow. An entry with `tiers`, `problems`, `me`, `my-groups` or a `filter` is asked of the catalog, as the user looking at the entity, which applies all of it; if the catalog cannot answer, it selects nothing. Without it, it shows on the Workflows page only. |
| `prefill` | mapping of text | Form fields filled from the entity it is started from, field name to template, such as `"{name}"` or `"{labels.env}"`; fields are `name`, `namespace`, `kind`, `spec.<field>`, `labels.<key>` and `annotations.<key>`. |
| `labels` | mapping of text | Labels for its runs, if the engine takes them, as templates with the fields of prefill, `{values.<field>}` for the form's values and `{entities.<field>.<path>}` for a field of the entity an entity field holds, as the user starting the run sees it. |
| `fields` | mapping | What kigumi adds to the engine's form fields, by field name. An `entity` field takes catalog entities: the form suggests those its `entity` selector selects, as the user may read them (`me` and `my-groups` are the user starting the run), and the engine asks the catalog, as that user, about each value, refusing one they may not read or the selector does not select, hands the run its full ref (`kind:namespace/name`, comma-separated when `multiple`), and adds it to what workflow.run.start is checked with. The field must be text in the engine. An entity field may also have `requires`, a permission name such as `workflows.field.use`: the user must hold it on each entity they pick, checked as them with the entity as the resource (its ref, in full) and the context `workflow`, this Workflow in full, `field`, the field's name, and `target`, the entity the run is for in full, left out when there is none. The form shows an entity they do not hold it on as one they cannot pick, and the engine refuses it when the run starts and when it is retried or run again; an engine that cannot ask permission.v1 refuses the run. A `picker` field takes the values of any picker.v1 picker, such as a region or a branch: the form draws that picker, and the engine asks its provider, as the user starting the run, to name each value (picker.v1 lookup), refusing one it answers as missing or not offered, and the run when the provider cannot answer. |
| `suspend` | mapping | Stops its scheduled runs, as a Kubernetes CronJob's suspend does: runs a schedule starts are skipped, while people may still start it. It is configuration, reviewed as the rest of the Workflow is; to stop a schedule now, as in an incident, pause it on the Workflow's page instead. kigumi does not change the engine for it: the run's gate step (kigumi workflow gate, see the workflows plugin) skips the run, so a Workflow whose engine runs no gate step is not suspended. After `until` its runs are no longer skipped, and the Workflow's status says to remove it. |
| `deployment` | mapping | Its runs are deployments: what the entity a run is for has live, and its history, on the entity's Deployments tab and for whatever else reads deployment-source.v1, through deployment-source-workflows. A run that succeeded deployed its version, live until a later one succeeds. Each is a parameter of the run, by its field name; an engine reports the ones asked for (workflow.v1 listRuns params). Only runs this Workflow's targets could be started for count, so a run labelled for another team's entity is not taken for its deployment. |
| `steps` | list of mappings | The pages of the form, each with a `title` and its `fields`. Without it, one page; fields in no step go on a last page. |
| `repositories` | list of mappings | The repositories its definition is kept in, each with the folder that holds it in a repository that holds more. |
| `triggers` | list of triggers | What starts its runs when something changes: a repository (a push, a pull request or a tag, filtered by branch and by the files changed, or an image pushed), another Workflow's run that ended, or a delivery event a tool sent, such as a service deployed. kigumi starts these runs itself, through the engine, when the scm plugin hears of the change from the git host, directly or through a forwarder such as Argo Events, or when a tool's event is taken in (cdevents.v1). Each run starts as the trigger's `serviceAccount` and goes through the run gate as any run does, so `suspend` and policies on workflow.run.start hold for it. A schedule is not one of these: it stays the engine's. |
<!-- /fields -->

How `targets` and `prefill` open the form from an entity is in the [workflows README](../../workflows/README.md#workflows-on-entity-pages), and how runs get `labels` in [workflow-dagu](../../workflow-dagu/README.md#run-labels).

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

### Workflow triggers

`spec.triggers` start runs when a repository changes. The globs they filter by, and every field below them, are in [Catalog entities](../../../kigumi/docs/catalog-entities.md#workflow-triggers).

```yaml
spec:
  targets:
    - {kinds: [component], types: [service]}
  triggers:
    - name: build-on-main
      serviceAccount: ci-builder         # runs start as this account
      repository:
        fromTargets: true                # each service's Repository, at its folder
        push:
          branches: {include: [main]}
          paths: {exclude: ["**/*.md"]}
      target: matchedEntities            # one run per service the push changed
```

Each trigger:

<!-- fields: Workflow.triggers -->
| Field | Type | Description |
|---|---|---|
| `name` | text | Its id, unique in the Workflow, in its decisions and its runs' trigger. Required. |
| `serviceAccount` | ref (`serviceaccount`) | Who its runs start as, a ServiceAccount the Workflow's owner also owns, whose `assumableBy` names the workflows plugin, which kigumi.yml lets assume accounts. It needs workflow.run.start on the Workflow, and to read the Repository and every entity a run is for; a trigger whose account lacks any of these starts nothing, and the Workflow's status says why. Required. |
| `workflowRun` | mapping | Start a run when a run of another Workflow ends, to chain them: build, then deploy. The service account needs workflow.run.read on that Workflow. Not with `repository` or `event`. |
| `event` | mapping | Start a run when a tool sends a delivery event about an entity, such as a service deployed or an incident detected, whichever tool it is (cdevents.v1, sent as CDEvents or through an IncomingWebhook). The service account needs cdevents.event.read on the entity, and to read it; an event about any other entity starts nothing. Not with `repository` or `workflowRun`. |
| `repository` | mapping | Which repository and which changes to it. At least one of `push`, `pullRequest` and `tag`, for a git Repository, or `image`, for an oci one; a kind of change it leaves out starts nothing. Not with `workflowRun` or `event`. |
| `when` | text | A CEL expression that must be true for a run to start, on top of the rest, such as `!trigger.actor.endsWith("[bot]")` or `trigger.files.exists(f, f.endsWith(".sql"))`. It has `trigger`, the change (event, ref, sha, actor, files, and for pull requests number, title, labels, source, draft; for workflowRun, run, workflow and status; for event, entity, outcome, name, environment, artifactId, url and data, the event's data in full), and `entity`, the entity the run is for, with matchedEntities, or the one an event is about. An expression that fails to run starts nothing, and the decision says why. |
| `debounce` | text | Wait this long after a change before starting, such as 2m: a newer change in the meantime, with the same concurrency key, replaces it, so a burst of pushes starts one run. 5s to 1h. |
| `rateLimit` | mapping | The most runs it starts in a minute; past it, changes start nothing and the Workflow's status says so. A guard against a loop or a flood, 30 when left out. |
| `target` | one of `workflow`, `matchedEntities` | workflow (the default): one run for the change. matchedEntities: one run for each entity its `targets` select whose repository folder holds a changed file, the deepest folder taking a file, as `kigumi catalog affected` answers; the run is for that entity. With `event`, one run for the entity the event is about, when its `targets` select it. |
| `fanOut` | mapping | For matchedEntities, the most runs one change starts; over it, none start and the Workflow's status says why. |
| `concurrency` | mapping | What happens when a change comes while a run it started for the same key is still going. queue (the default): the newer waits, and of several waiting only the newest runs. cancelPrevious: the older is stopped, where the engine can stop runs, else queued. allow: both run. The key is ref, the branch or tag; entity, the entity the run is for; or ref+entity. For an event, ref is the entity with the event's type, environment and name, so a deploy to staging never holds back one to production. |
| `with` | mapping of text | Values for the form's fields, field name to template. A template has the fields of `prefill`, of the entity the run is for or an event is about, and `{trigger.<field>}`: ref, the branch or tag's short name; sha, the commit; before, the commit before a push; repository, the Repository's ref; event, push, pullRequest, tag, image, workflowRun or a delivery event's type; number, a pull request's; actor, the git host's or registry's login of who pushed; for an image, tag, digest and image (`oci://<host>/<path>`); for a delivery event, entity, outcome, name, environment, artifactId, url, repositoryUrl and description. What a tool sent is its own text: quote it in the workflow's scripts. The run also gets all of them as KIGUMI_TRIGGER, one JSON object, where the workflow asks for it. |
| `reportStatus` | mapping | Report each run to the git host as a commit status (a check), pending when it starts, then success or failure. The scm plugin needs a credential that may write statuses on that host. |
<!-- /fields -->

Its `repository`:

<!-- fields: Workflow.triggers.repository -->
| Field | Type | Description |
|---|---|---|
| `ref` | ref (`repository`) | The Repository. |
| `fromTargets` | boolean | The repositories of the entities its `targets` select, each at the folders they name: a change starts a run only when it touches one of their folders, for the monorepo shared by many services. Needs `targets` and `target: matchedEntities`. |
| `push` | mapping | Pushes to branches. |
| `pullRequest` | mapping | Pull requests (merge requests), opened or updated. |
| `image` | mapping | Images pushed to an oci Repository, which the registry plugin hears of from the registry. Needs `ref`, and is not with `push`, `pullRequest`, `tag` or `target: matchedEntities`. A run gets the tag and digest in `{trigger.tag}` and `{trigger.digest}`; deploy by the digest, which a tag pushed again cannot change. |
| `tag` | mapping | Tags pushed. |
| `onUnknownPaths` | one of `run`, `skip` | What to do when the files changed are not known in full, such as a push too big for the git host to list: run (the default), as if the paths matched, or skip. |
| `skipMarkers` | `default`, `none` or a mapping with `markers` | Commit messages that skip the run: default, the usual `[skip ci]`, `[ci skip]` and `***NO_CI***`; none; or your own list. The newest commit's message is read when the change is heard of and never kept. |
<!-- /fields -->

## Documentation

A set of documentation pages: a guide, a runbook, a team handbook, decision records. The pages stay where they are written, in a repository or a folder; the entity says where they are and what they document.

<!-- fields: Documentation -->
| Field | Type | Description |
|---|---|---|
| `type` | text | What it is, by convention, not from a fixed set. Such as `guide`, `runbook`, `reference`, `adr`. |
| `lifecycle` | text | Where it is in its life, by convention, not from a fixed set. Such as `experimental`, `production`, `deprecated`. |
| `owner` | ref (`group` or `user`) | Who keeps it up to date, a group or a user (`user:<name>`). |
| `source` | text | Where the pages are, as `<scheme>:<location>` for the docs source of that scheme, such as `fs:handbook/payments` or `git:https://github.com/acme/payments#docs`. Required. |
| `documents` | list of refs (`component` or any kind) | What it documents; write `system:<name>` and so on for other kinds. Without it, it is about no entity in particular. |
| `siblings` | list of mappings | Other documentation next to this one, such as a repository checked out beside it, that relative links leave the source for: a link whose path, from the source's folder, is `path` or under it goes to the page of that Documentation at the rest of the path, as a `doc:` link does, and shows as text to a reader who may not read it. The longest `path` that matches wins. Other links that leave the source lead nowhere. |
| `repositories` | list of mappings | The repositories its pages are kept in, each with the folder that holds them in a repository that holds more. |
<!-- /fields -->

```yaml
apiVersion: kigumi/v1
kind: Documentation
metadata: {name: receipts-runbook, title: Receipts runbook}
spec:
  type: runbook
  owner: dev
  source: fs:handbook/receipts
  documents: [receipts]
```

## Group

A team, department or any other set of people. Groups nest with `parent`; membership can be declared on the group (`members`), on the user (`memberOf`) or both.

<!-- fields: Group -->
| Field | Type | Description |
|---|---|---|
| `type` | text | What it is, by convention, not from a fixed set. Such as `team`, `department`, `organization`. |
| `profile` | profile | How the User or Group is shown, with `displayName`, `email`, `picture`, an image URL, and `timezone`. |
| `parent` | ref (`group`) | The group it is part of. |
| `members` | list of refs (`user`) | Its members. |
<!-- /fields -->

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

<!-- fields: User -->
| Field | Type | Description |
|---|---|---|
| `profile` | profile | How the User or Group is shown, with `displayName`, `email`, `picture`, an image URL, and `timezone`. |
| `memberOf` | list of refs (`group`) | The groups the user is in. |
<!-- /fields -->

The catalog API's `email` filter matches `profile.email`.

```yaml
apiVersion: kigumi/v1
kind: User
metadata: {name: alice}
spec:
  profile: {displayName: Alice, email: alice@example.com}
  memberOf: [admins]
```

## ServiceAccount

A non-human identity, such as a CI pipeline or a bot, that a team owns. It is never a person and never signs in: it acts with API tokens its team's members make for it, as `serviceaccount:<namespace>/<name>`, with the access of its groups (`memberOf`) and whatever policies grant it by name. Declaring it here, through the review your catalog's source has, is what creates it; removing it, or its owner, stops every token it has.

<!-- fields: ServiceAccount -->
| Field | Type | Description |
|---|---|---|
| `type` | text | What it is, by convention, not from a fixed set. Such as `ci`, `bot`, `integration`. |
| `owner` | ref (`group`) | The team responsible for it, whose members manage its tokens. Required. |
| `memberOf` | list of refs (`group`) | The groups it is in, whose access it gets. Its owner is not one unless listed. |
| `assumableBy` | list of text | The plugins, by name, that may act as it for work its team runs, such as `workflows`, which starts a Workflow trigger's runs as the account the trigger names. It takes both keys: a plugin listed here, its owner's, and one kigumi.yml lets assume accounts (`plugins[].assumeServiceAccounts`), the operator's. Each time a plugin takes its identity, the audit log keeps what for. Leave it out for none. |
| `federation` | list of mappings | Which machines may act as it without a stored secret: tokens their own platform signed, such as a GitHub Actions job's ID token, that the provider of token-exchange.v1 exchanges for a short-lived token of this account. Each rule names an issuer the provider accepts and the claims a token must have, all of them; a token any rule accepts may be exchanged. Claims are matched whole, a `*` standing for any run of characters, and a list matches any of its values. Keep them narrow, to one repository and branch or environment: whoever can get the platform to sign a matching token acts as the account. The provider may require some claims in every rule and pins others for every token of an issuer. |
<!-- /fields -->

`owner` is required and is a team, never a person, so the account outlives whoever set it up. Its owner is not one of its groups unless `memberOf` lists it: give it the access the job needs, not the whole team's.

```yaml
apiVersion: kigumi/v1
kind: ServiceAccount
metadata: {name: deploy-bot, description: Deploys payments from CI}
spec:
  type: ci
  owner: dev
  memberOf: [deployers]
```

## Schedule

When something applies: business hours, an on-call rotation's quiet hours, a maintenance window, a team's holidays. Plugins read a schedule by its ref, such as a notification policy that mutes during it, so one schedule serves every plugin that needs it, and changing it changes them all. It is recurring `intervals`, in [Alertmanager's time interval](https://prometheus.io/docs/alerting/latest/configuration/#time_interval) grammar, and one-off `periods`, all in its `timezone`; it is active when any interval or period is.

<!-- fields: Schedule -->
| Field | Type | Description |
|---|---|---|
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). Required. |
| `timezone` | text | The IANA time zone its times and dates are in. Such as `Asia/Tokyo`, `Europe/Stockholm`, `UTC`. Required. |
| `type` | text | What kind of schedule it is, which plugins may group it by, such as a calendar showing holidays apart from business hours. Any name; these are the usual ones. Such as `business-hours`, `holidays`, `maintenance`, `freeze`, `on-call`. |
| `intervals` | list of mappings | Recurring times, as Alertmanager's time intervals: each matches when all the fields it has match, a field it leaves out matching always. A range is `start:end`, both included, or one value. |
| `periods` | list of mappings | One-off times, such as holidays or a maintenance window. `start` and `end` are each a date, `2027-01-01`, or a time, `2027-01-01T22:00`, in `timezone` unless it says its offset. A date as `end` is included to the end of its day; a time is not. Without `end`, a date `start` is that one day. |
| `recurrences` | list of mappings | Repeating times that count from a start, which `intervals` cannot say: every other day, every two weeks, the last Friday of each month, every quarter from a date. Each occurrence is at `start`'s time of day and as long as `start` to `end`, by the clock in `timezone`, so a summer time change moves no occurrence. Occurrences fall every `every` units from `start`'s, on the days in each unit that the fields it has keep, from `start` on. A unit with no field saying which days takes `start`'s: weeks its weekday, months its day of the month, years its month and day. |
<!-- /fields -->

Each of `intervals`, matching when all the fields it has match:

<!-- fields: Schedule.intervals -->
| Field | Type | Description |
|---|---|---|
| `times` | list of mappings | Times of day, each from `start` (included) to `end` (not), as `HH:MM`, `end` up to `24:00`. A range never crosses midnight: `22:00`-`06:00` is two, `22:00`-`24:00` and `00:00`-`06:00`. |
| `weekdays` | list of text | Days of the week, such as `monday:friday` or `saturday`. |
| `daysOfMonth` | list of text or integers | Days of the month, 1 to 31, or counted back from its last day, -1 to -31, such as `1:5`, `15` or `-3:-1`. |
| `months` | list of text or integers | Months, by name or 1 to 12, such as `january:march` or `12`. |
| `years` | list of text or integers | Years, such as `2027` or `2027:2030`. |
<!-- /fields -->

Each of `intervals[].times`:

<!-- fields: Schedule.intervals.times -->
| Field | Type | Description |
|---|---|---|
| `start` | text | A time of day, `HH:MM`. Required. |
| `end` | text | A time of day, `HH:MM`. Required. |
<!-- /fields -->

Each of `periods`:

<!-- fields: Schedule.periods -->
| Field | Type | Description |
|---|---|---|
| `start` | text | A date, `2027-01-01`, or a time, `2027-01-01T22:00`, with its offset or in `timezone`. Required. |
| `end` | text | A date, `2027-01-01`, or a time, `2027-01-01T22:00`, with its offset or in `timezone`. |
| `title` | text | What it is, such as `New Year's Day`. |
<!-- /fields -->

```yaml
apiVersion: kigumi/v1
kind: Schedule
metadata: {name: business-hours, title: Business hours}
spec:
  owner: dev
  timezone: Asia/Tokyo
  intervals:
    - weekdays: ["monday:friday"]
      times: [{start: "09:00", end: "18:00"}]
---
apiVersion: kigumi/v1
kind: Schedule
metadata: {name: jp-holidays, title: Japanese public holidays}
spec:
  owner: platform
  timezone: Asia/Tokyo
  periods:
    - {start: 2027-01-01, title: "New Year's Day"}
    - {start: 2027-05-03, end: 2027-05-05, title: Golden Week}
```

kigumi ships no holiday data: it goes stale and differs by country and company. Write holidays as periods, reviewed like any change, or load them from a public or company iCalendar feed with a catalog source. A schedule the catalog cannot use as written, such as one with a time zone that does not exist or a range that ends before it starts, is shown with a problem naming the field, and its readers treat it as missing rather than guess.

## Environment

A place software runs, such as production in Europe, a team's staging or a shared sandbox. What runs in several environments has an [Instance](#instance) in each, which names its environment; a component or resource that runs in one only may name it itself, with `environment`. The environment does not list them: its page shows what is in it (`environmentOf`).

<!-- fields: Environment -->
| Field | Type | Description |
|---|---|---|
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). Required. |
| `tier` | one of `production`, `staging`, `testing`, `development`, `other` | What class of place it is. `other` is any that is none of these, such as a sandbox; finer detail, such as a region, goes in labels. Required. |
<!-- /fields -->

`tier` is from a fixed set, so policies and plugins tell production from the rest by tier, never by name or label: `prod-eu` and `prod-jp` are both `production`, and a new production environment is treated as one the moment it is declared. Finer detail, such as a region or a cloud account, goes in labels. permission-rbac's `tier()` reads it, so a policy can, for example, refuse runs that touch production during a change freeze.

```yaml
apiVersion: kigumi/v1
kind: Environment
metadata: {name: prod-eu, title: Production (EU), labels: {region: eu-north-1}}
spec:
  owner: platform
  tier: production
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: payments-eu}
spec:
  type: service
  owner: payments
  environment: prod-eu
```

## Repository

Where code, configuration, images or charts are kept: a git repository, a registry's OCI repository, or a Helm chart repository. kigumi only declares it. Tools act on it with their own access, and its credentials are named by where they are kept, never written.

<!-- fields: Repository -->
| Field | Type | Description |
|---|---|---|
| `type` | one of `git`, `oci`, `helm` | What kind of repository it is: `git`, `oci` (an OCI registry's repository, such as container images) or `helm` (a Helm chart repository served over HTTPS). Required. |
| `url` | text | Where it is, and what it is known by: no two repositories have the same. For git, its https URL, the page or the clone URL, such as `https://github.com/acme/payments`; for helm, its https or `oci://` URL; for oci, `oci://` and the registry's host and repository, such as `oci://ghcr.io/acme/payments`. Never with a user name or password. Such as `https://github.com/acme/payments`, `oci://ghcr.io/acme/payments`. Required. |
| `sshUrl` | text | For git, its SSH clone URL, for tools that clone with an SSH key, such as `git@github.com:acme/payments.git`: of the same repository as `url`. Such as `git@github.com:acme/payments.git`. |
| `owner` | ref (`group` or `user`) | Who is responsible for it, a group or a user (`user:<name>`). Required. |
| `purpose` | text | What it holds, by convention, not from a fixed set. Such as `source`, `gitops`, `images`, `charts`, `config`, `docs`. |
| `lifecycle` | text | Where it is in its life, by convention, as a component's. `archived` is one that changes no more: what starts from its changes leaves it out. Who uses a `deprecated` one is warned. Such as `production`, `deprecated`, `archived`. |
| `defaultBranch` | text | For git, the branch changes are made to, such as `main`. Such as `main`. |
| `credentials` | mapping | Where the credentials tools use with it are kept, by store and key, never the credentials: `read` to read it, `write` to change it and, for git, `webhook`, the secret its host signs the events it sends with. |
<!-- /fields -->

```yaml
apiVersion: kigumi/v1
kind: Repository
metadata: {name: payments}
spec:
  type: git
  url: https://github.com/acme/payments
  sshUrl: git@github.com:acme/payments.git
  owner: payments
  purpose: source
  defaultBranch: main
  credentials:
    read: {store: vault, key: repos/payments, property: token}
---
apiVersion: kigumi/v1
kind: Component
metadata: {name: payments-api}
spec:
  owner: payments
  repositories:
    - {repository: payments, path: services/payments-api}   # a folder of a monorepo
    - {repository: payments-gitops}                          # the whole repository
```

Components, Instances, APIs, Resources, Systems, Documentation and Workflows name the repositories they are kept in with `spec.repositories`, each a Repository and, in a repository that holds more than them, their folder. That folder is what tells whose a file is, as in a CODEOWNERS file: the deepest folder that holds it wins.

- **The URL is its identity.** The page, the https clone URL and the SSH one of a repository are the same: `https://github.com/Acme/payments.git`, `git@github.com:acme/payments` and `ssh://git@github.com/acme/payments` are all `github.com/acme/payments`. GitLab subgroups, Bitbucket Data Center's `scm/` and `projects/…/repos/…`, Azure DevOps' `_git/` and `v3/` forms and registries' `oci://` are read the same way. Several Repositories may have one URL, such as one per team; all of them count.
- **What only git has** (`sshUrl`, `defaultBranch`, `credentials.webhook`) on an `oci` or `helm` repository is a problem, as is a `url` and `sshUrl` of two repositories, or a `url` with a user name, a query or a fragment.
- **`lifecycle: deprecated`** warns every entity that names it; **`archived`** is one that changes no more.
- **Secrets are never written.** `credentials` name where each is kept, `{store, key, property}`; an entity with what looks like a secret anywhere in it, such as a token or a password in a URL, is not loaded at all.

The Repository's page shows where it is, its credentials by where they are kept and **Used by**: every entity kept in it, with its folder. The page of an entity that names repositories has a **Repositories** card.

`kigumi catalog affected` asks the catalog which entities a change touches and who owns them, for CI:

```sh
kigumi catalog affected --base origin/main                    # a table: entity, folder, owner, files
kigumi catalog affected --base origin/main --kind component --folders   # one folder a line, for a build matrix
kigumi catalog affected --base origin/main --fail-on-unowned  # exit 3 when a changed file is in no entity's folder
```

It answers from `catalog.v1` `lookupRepository`, which a tool calls with the repository's URL and the paths.
