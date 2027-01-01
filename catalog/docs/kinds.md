# Entity kinds

What each kind is for, with an example to copy. [Entity files](file-format.md) explains how to write refs.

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
| [SecretStore](#secretstore) | A team's place in a secret backend, such as a folder in Vault |

Plugins can add [other kinds](#other-kinds), such as permission-rbac's `Policy`.

## What every kind shares

Every kind takes the same [`metadata`](../../../kigumi/docs/catalog-entities.md#metadata): a name, and optionally a namespace, title, description, labels, annotations, tags and links. Some [annotations](../../../kigumi/docs/catalog-entities.md#metadataannotations) have a meaning to kigumi.

Pages show the title. They add the name in brackets when the two differ by more than letter case.

In `spec`, the catalog checks the fields that refer to other entities. Other fields are kept as written. So the usual values of `type` and `lifecycle` are conventions, and you can use your own. The common ones keep filters and graphs easy to read.

### Links

Link to what is outside the catalog, such as a dashboard or a chat channel. The shape is Backstage's:

```yaml
metadata:
  links:
    - url: https://github.com/acme/payments   # required: http or https, no user name or password
      title: Source                           # the URL's host when left out
      icon: git-branch                        # link when left out
      type: repo                              # what the link is
```

The Links card on the Overview lists them in order and opens them in a new tab. `icon` is one of [kigumi's icons](../../ui-shell/docs/plugin-pages.md#icons), since pages load none from other sites. An entity has at most 50 links.

A mistake in a link is a problem on the entity, which still loads:

- A link without a usable URL is left out.
- An unknown icon shows as `link`.
- A title over 200 characters is cut.

### Nothing can be inside itself

Domains, systems, components and groups can nest. A loop, such as two domains that are each other's subdomain, is an error on each entity in it, naming the whole loop. The entities still load, and whatever follows the hierarchy stops where the loop closes.

## Component

Software that you build, deploy and own: a service, a website, a library.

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

Use `subcomponentOf` for a part of a component, such as a worker of a service. The component's **Contains** tab lists its parts. Without any that you can read, there is no such tab.

If it runs in several environments, add an [Instance](#instance) for each.

[All fields of Component](../../../kigumi/docs/catalog-entities.md#component)

## Instance

A component or resource as it runs in one environment, such as payments in production.

- **The component** holds what is true everywhere: its owner, system, APIs and docs.
- **The instance** holds what differs: where it runs, what it depends on there, and the annotations that find it in deploy tools.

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

Deploys, runs and status are about instances. Name them `<component>-<environment>`. A [ValidationRule](../../catalog-validation/README.md) can hold a team to that.

**What it takes from the component.** Leave out `type` and `owner`, and the instance has its component's. Its page shows where each came from. Set one only where it differs, such as an on-call team that answers for production. `type` is what the thing is, never how it runs.

These values come before any [default](defaults-and-checks.md#entity-defaults), so a default never covers them. Defaults rules see the instance with them filled in.

**It is inside the component.** An instance of payments is also within payments' system and domain. Rules and selectors with `within` that cover the component cover its instances too.

**Two mistakes are errors:**

- Two instances of one component in the same environment. Regions are separate environments.
- `environment` on a component or resource that has instances. If it runs in one place only, name the environment there and have no instances.

**`dependsOn`** names other instances, such as the ledger in production. It can also name components and resources that have none, such as a shared service.

[All fields of Instance](../../../kigumi/docs/catalog-entities.md#instance)

## API

What one component offers and others call. Link it from both sides, with `providesApis` and `consumesApis` on the components.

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

Put an OpenAPI document in `definition`, and [catalog-api-docs](../../catalog-api-docs/README.md) shows it on the API's page.

[All fields of API](../../../kigumi/docs/catalog-entities.md#api)

## Resource

Something a component needs to run that you don't build: a database, a bucket, a queue, a cluster.

```yaml
apiVersion: kigumi/v1
kind: Resource
metadata: {name: payments-db, description: Payments PostgreSQL database}
spec:
  type: database
  owner: dev
  system: billing
```

[All fields of Resource](../../../kigumi/docs/catalog-entities.md#resource)

## System

Components, APIs and resources that together provide one capability. They point at the system with `system`. It doesn't list them.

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

Split a large system with `subsystemOf`, such as the payments engine and the ledger of a core banking system. Different teams can own each part. A subsystem names its own `owner` and `domain`: it takes nothing from its parent.

A system's **Contains** tab lists its subsystems, then its components, APIs and resources.

[All fields of System](../../../kigumi/docs/catalog-entities.md#system)

## Domain

A business area. Systems point at it with `domain`, and a smaller area with `subdomainOf`. A division, its domains and their systems then form one tree.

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

A subdomain is a smaller business area. A subsystem is a technical part of one system. A domain's **Contains** tab lists its subdomains, then its systems.

[All fields of Domain](../../../kigumi/docs/catalog-entities.md#domain)

## Workflow

Something people can start from the [workflows](../../workflows/README.md) plugin: a form, then a run in a workflow engine.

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

The form's fields come from the engine. `steps` only arranges them into pages. The [workflows README](../../workflows/README.md) covers the rest, such as opening the form from an entity, entity fields and approvals. How runs get their labels is in [workflow-dagu](../../workflow-dagu/docs/writing-dags.md#run-labels).

[All fields of Workflow](../../../kigumi/docs/catalog-entities.md#workflow)

### Workflow triggers

Start runs when something changes, such as a push to a repository:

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

A trigger can also wait for a pull request, a tag, an image, the end of another Workflow's run, or an event a tool sends. All fields are in [Workflow: triggers](../../../kigumi/docs/catalog-entities/workflow.md#triggers), and the names you filter by in [globs](../../../kigumi/docs/catalog-entities/workflow.md#globs).

## Documentation

A guide, a runbook, a team handbook or decision records. The pages stay where they are written, in a repository or a folder. The entity tells where they are and what they document.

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

[All fields of Documentation](../../../kigumi/docs/catalog-entities.md#documentation)

## Group

A team, department or any other set of people. Groups nest with `parent`. Declare membership on the group (`members`), on the user (`memberOf`), or both.

```yaml
apiVersion: kigumi/v1
kind: Group
metadata: {name: dev, description: Product developers}
spec:
  type: team
  profile: {displayName: Dev}
  parent: engineering
```

Backstage's `children` isn't read. Name the `parent` on the child instead.

[All fields of Group](../../../kigumi/docs/catalog-entities.md#group)

## User

A person.

```yaml
apiVersion: kigumi/v1
kind: User
metadata: {name: alice}
spec:
  profile: {displayName: Alice, email: alice@example.com}
  memberOf: [admins]
```

With [`auth.users: catalog`](../README.md#sign-in-from-the-catalog), core finds the User for whoever signs in. For auth-basic that is `user:default/<login name>`. Their groups come from their `memberOf` relations, and their name and email from `profile`.

The catalog API's `email` filter matches `profile.email`.

[All fields of User](../../../kigumi/docs/catalog-entities.md#user)

## ServiceAccount

An identity for a CI pipeline or a bot. A team owns it. It never signs in: it acts with API tokens that members of the team make for it, as `serviceaccount:<namespace>/<name>`.

```yaml
apiVersion: kigumi/v1
kind: ServiceAccount
metadata: {name: deploy-bot, description: Deploys payments from CI}
spec:
  type: ci
  owner: dev
  memberOf: [deployers]
```

- **Declaring it here creates it,** through whatever review your catalog has. Removing it, or its owner, stops every token it has.
- **`owner` is required, and is a team,** so the account outlives whoever set it up.
- **Its access** is that of the groups in `memberOf`, and what policies grant it by name. The owner isn't one of its groups unless you list it. Give it what the job needs, not everything the team has.

[All fields of ServiceAccount](../../../kigumi/docs/catalog-entities.md#serviceaccount): also how a plugin or a CI job can act as it

## Schedule

When something applies: business hours, a maintenance window, a team's holidays. Plugins read it by its ref, such as a notification policy that mutes during it. Change it once, and it changes for all of them.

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

| Field | For |
|---|---|
| `intervals` | Times of the week, month or year, in [Alertmanager's grammar](https://prometheus.io/docs/alerting/latest/configuration/#time_interval). |
| `periods` | One-off times, such as a holiday. |
| `recurrences` | Times that count from a start, such as every two weeks. |

All are in the schedule's `timezone`. It is active when any of them is.

**Holidays:** kigumi ships none, since they differ by country and company. Write them as periods, or load a calendar feed with [catalog-source-ical](../../catalog-source-ical/README.md).

**Mistakes:** a schedule with a time zone that doesn't exist, or a range that ends before it starts, gets a problem naming the field. Whatever reads it treats it as missing.

[All fields of Schedule](../../../kigumi/docs/catalog-entities.md#schedule)

## Environment

A place software runs, such as production in Europe, a team's staging or a shared sandbox.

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

The environment doesn't list what is in it. Its page does. What runs in several environments has an [Instance](#instance) in each.

**Use `tier` to tell production from the rest.** It has a fixed set of values, so policies and plugins never have to read names or labels. `prod-eu` and `prod-jp` are both `production`, and a new one counts from the moment you declare it. A permission-rbac policy can read it with `tier()`, for example to refuse runs on production during a change freeze.

Put finer detail, such as a region or a cloud account, in labels.

[All fields of Environment](../../../kigumi/docs/catalog-entities.md#environment)

## Repository

Where code, configuration, images or charts are kept: a git repository, an OCI repository of a registry, or a Helm chart repository. kigumi only declares it. Tools act on it with their own access.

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
    read: {store: payments-prod, key: github, property: token}   # a SecretStore, and a key in it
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

The [Repositories guide](../../guides/repositories.md) covers monorepos, secrets, and finding what a change touches in CI.

- **The URL is its identity.** The page, the https clone URL and the SSH one are the same repository: `https://github.com/Acme/payments.git` and `git@github.com:acme/payments` are both `github.com/acme/payments`. The forms of GitLab, Bitbucket Data Center, Azure DevOps and registries are read the same way.
- **Several Repositories can have one URL,** such as one for each team. All of them count.
- **In a monorepo, name the folder** in `spec.repositories`. A file belongs to the deepest folder that holds it, as in a CODEOWNERS file.
- **`lifecycle: deprecated`** warns every entity that names it. **`archived`** is for one that no longer changes.
- **Secrets are never written.** `credentials` name where each one is kept. An entity that seems to hold a secret, such as a token or a password in a URL, isn't loaded at all.

These are problems:

- `sshUrl`, `defaultBranch` or `credentials.webhook` on an `oci` or `helm` repository. Only git has them.
- A `url` and `sshUrl` of two different repositories.
- A `url` with a user name, a query or a fragment.

The Repository's page shows where it is, where its credentials are kept, and **Used by**: every entity kept in it, with its folder. An entity that names repositories has a **Repositories** card.

[All fields of Repository](../../../kigumi/docs/catalog-entities.md#repository)

## SecretStore

A team's place in a secret backend, such as a folder in Vault. Entities name the store and a key in it. Tools read the value there with their own access, and kigumi never does.

```yaml
apiVersion: kigumi/v1
kind: SecretStore
metadata: {name: payments-prod}
spec:
  owner: payments
  connection: vault              # a connection the administrators declare
  path: teams/payments/prod
---
apiVersion: kigumi/v1
kind: Instance
metadata: {name: receipts-prod}
spec:
  instanceOf: receipts
  environment: production
  secretPaths:
    - {store: payments-prod, path: receipts}   # every secret in teams/payments/prod/receipts
```

- **Name a secret** with `{store, key, property}`, as a Repository's `credentials` and a Workflow's `secrets` do. The key is under the store's `path`.
- **Name a folder** with `spec.secretPaths` on a Component or Instance. If production and development have different secrets, use the instances.
- **Have several stores** if that helps, such as one for production and one for development.
- **`sharedWith`** lets other groups' entities use the store. It doesn't let those groups see what else is in it.
- **A path can't leave the store.** One with `..`, or a `/` at its start or end, is a problem.

[All fields of SecretStore](../../../kigumi/docs/catalog-entities.md#secretstore)

## Other kinds

A plugin or your organization can add kinds, each in a group of its own. permission-rbac's `Role`, `RoleBinding` and `Policy` are in `rbac.kigumi`. Load them with [`extraKindSchemas`](../README.md#extra-kinds).

- **Refs and pages use the group:** `policy.rbac.kigumi:kigumi-system/guard`. A file, a URL or the kind filter can leave it out while only one loaded group has the kind.
- **Ref fields the schema declares** make relations, as a built-in kind's do. Any ref can name the kind if its field allows it. The rest of `spec` is kept as written.
- **Selectors match the kind exactly.** `component` is only the built-in kind, and `policy.rbac.kigumi` only permission-rbac's. So a new kind never changes what your layouts, pickers and extensions select.

### Kinds that plugins add

<!-- kinds: Made from the schemas by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this part. -->

The page of each plugin explains its kinds, with a picture of how they connect where there is more than an owner.

| Kind | Plugin | Group | Relations |
|---|---|---|---|
| DefaultRule | [catalog-defaults](../../catalog-defaults/README.md) | `defaults.kigumi` | `ownedBy` |
| ValidationRule | [catalog-validation](../../catalog-validation/README.md) | `validation.kigumi` | `ownedBy` |
| SoftwareSupport | [end-of-life](../../end-of-life/README.md) | `endoflife.kigumi` | `ownedBy` |
| IncomingWebhook | [event-intake](../../event-intake/docs/incoming-webhooks.md) | `events.kigumi` | `ownedBy`, `sendsAs` |
| NotificationPolicy | [notifications](../../notifications/docs/routing.md) | `notify.kigumi` | `routesFor`, `usesSchedule` |
| EventSubscription | [notify-webhook](../../notify-webhook/README.md) | `notify.kigumi` | `ownedBy`, `deliversTo`, `deliversAs` |
| OutgoingWebhook | [notify-webhook](../../notify-webhook/README.md) | `notify.kigumi` | `ownedBy`, `sharedWith` |
| Policy | [permission-rbac](../../permission-rbac/docs/policies.md) | `rbac.kigumi` | None |
| Role | [permission-rbac](../../permission-rbac/docs/policies.md) | `rbac.kigumi` | None |
| RoleBinding | [permission-rbac](../../permission-rbac/docs/policies.md) | `rbac.kigumi` | `grantsTo` |
| RatingScale | [scorecards](../../scorecards/README.md) | `scorecard.kigumi` | `ownedBy` |
| Scorecard | [scorecards](../../scorecards/README.md) | `scorecard.kigumi` | `ownedBy`, `ratesWith` |
| ScorecardExemption | [scorecards](../../scorecards/README.md) | `scorecard.kigumi` | `ownedBy`, `exemptsFrom` |
| RiskAcceptance | [security](../../security/README.md) | `security.kigumi` | `ownedBy`, `acceptsRiskFor` |

<!-- /kinds -->

### Add your own

[Other kinds](../../../kigumi/docs/catalog-entities/other-kinds.md) in core's docs shows how to write a schema. Checks and editors use the same one.
