# workflows

Self-service workflows for [kigumi](https://kigumi.sadman.xyz/kigumi). People pick a workflow, fill in a guided form, review it and start a run. They never need to know which engine runs it.

- **Workflows page:** every workflow you may read, grouped into [categories](#categories).
- **Guided forms:** fields on pages, checked as you go, with a review before the start.
- **Workflows tab** on an entity's page: only the workflows meant for it, with fields filled in. See [Workflows on entity pages](#workflows-on-entity-pages).
- **Runs tab** on an entity's page: its runs from every engine, with steps, logs and actions. See [Runs](#runs).
- **Triggers tab** on a Workflow's page: what starts it by itself, and what each change led to. See [Triggers](#triggers).

The engine is a plugin of its own, such as [workflow-dagu](../workflow-dagu/README.md). It keeps schedules, pauses and approvals; kigumi shows them.

## Quick start

Install the plugin and an engine (any `workflow.v1` plugin):

```yaml
plugins:
  - name: workflows
    run: ./kigumi-plugins/workflows/bin/workflows
  - name: my-engine
    run: ./bin/my-engine
```

Then add a [`Workflow`](../catalog/docs/kinds.md#workflow) to the catalog:

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: restart-service
  title: Restart a service
spec:
  type: operations
  owner: platform
  engine: my-engine
  workflow: restart-service      # the engine's own workflow
  steps:
    - title: Details
      fields: [SERVICE, ENV, REASON]
```

The form's fields come from the engine. `steps` puts them on pages, and fields in no step go on a last page.

## Guides

| You want to | Read |
|---|---|
| Shape a form: let people pick entities, fill fields in from an entity | [Forms](docs/forms.md) |
| Start runs on a push, an image, another run or a tool's event | [Triggers](docs/triggers.md) |
| Hold runs back during a change freeze, or suspend a schedule | [The run gate](docs/run-gate.md) |
| Understand a problem shown on a Workflow | [Checks](docs/checks.md) |

## How a run starts

```mermaid
sequenceDiagram
    autonumber
    box rgba(14,165,233,0.1)
        participant U as User
    end
    box rgba(22,163,74,0.1)
        participant W as workflows
        participant E as Engine plugin
    end
    box rgba(100,116,139,0.1)
        participant D as Engine
    end

    U->>W: open a workflow
    W->>E: its fields?
    E->>D: its parameters?
    E-->>W: form fields
    U->>W: fill in, start
    W->>E: start, with<br/>values, entity
    Note over E: checks permission<br/>and values
    E->>D: start, with<br/>labels
    E-->>W: link to the run
    U->>W: open Runs tab
    W->>E: its runs?
    E->>D: runs with<br/>its labels?
```

A workflow's form shows "Runs on" and its engine, linked to the workflow there. The name is the engine plugin's `title` in `kigumi.yml`, else its own.

## Categories

A Workflow's `spec.type` is a short id, such as `cicd`. `categories` turns the ids into sections of the Workflows page, in your order:

```yaml
config:
  categories:
    - {type: scaffold, title: Scaffold}
    - {type: cicd, title: CI/CD}
    - {type: operations, title: Operations}
```

Workflows of another type, or none, go under **Other**. Without `categories`, each type gets its own section.

## Workflows on entity pages

Turn on the Workflows tab for the entities you want:

```yaml
config:
  entityTab:
    match: {kinds: [component], types: [service]}
```

Each Workflow then names the entities it is for, and the fields to fill in from them. See [Forms](docs/forms.md#start-it-from-an-entity).

The tab shows only when the user may read a workflow for the entity. To always show it, use the catalog's [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards).

## Runs

The Runs tab, and a card on the Overview, list an entity's runs from every engine, newest first. Each run names its engine. A run opens in a dialog with its steps as a graph or timeline, outputs, logs and actions.

By default they are on components and workflows that some engine has runs of. The catalog's [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards) can show them on the others too. To choose the entities:

```yaml
config:
  runs:
    match: {kinds: [component, workflow], not: [{types: [library]}]}
```

- **Who sees what:** the engine decides. The plugin asks each engine as the signed-in user, and offers only the actions they may take.
- **Order:** by when a run started, else when it was queued.
- **An engine that fails** or takes more than five seconds is named above the list. The other engines' runs still show. An engine that keeps no runs is left out.
- **Live:** the list and the dialog update when an engine publishes a change. They also ask again every minute, or as often as the engine's `refresh` when no events arrive.
- **Links:** a run is at `#run=<engine>/<run id>` on the tab. Its starter, Workflow and entity parameters link to their catalog pages, with a [preview](../ui-shell/docs/plugin-pages.md#kigumi-entity-ref).

After a start, the form links to the run here when the engine answers how, else to the engine.

### The badge

The Runs tab has a [badge](../../kigumi/docs/plugins/badges.md) (`workflows/runs`), for the first of these that applies:

| Badge | When |
|---|---|
| A number, amber | Runs wait for your approval, however old they are. |
| A number, blue | Some of the latest runs are queued, waiting or running. It looks at 20 for each engine. |
| `failed`, red | The newest run failed. |

It counts only runs you may see, and updates a second after an event about the entity. The catalog's layout can put it on another tab, or leave it out with `badge: none`.

### Runs waiting for approval

An approval, such as before a production deploy, is a step of the engine's workflow. The run waits there until someone decides.

The Runs tab shows what is asked, the values to give and what to review, such as a plan. Reviewing needs the permission to read the run's logs. People with `workflow.wait.use` get **Approve** and **Reject**, and can add a reason.

From a terminal:

```sh
kigumi workflow waiting default/receipts-deploy-dev
kigumi workflow run approve default/receipts-deploy-dev <engine>/<run id> --input ticket=CHG-42
kigumi workflow run reject default/receipts-deploy-dev <engine>/<run id> --reason "wrong build"
```

Or through the API, where `plan` is the waiting step:

```sh
curl -X POST -H "Authorization: Bearer $KIGUMI_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"entity": "workflow:default/receipts-deploy-dev", "decision": "approve", "inputs": {"ticket": "CHG-42"}}' \
  "$KIGUMI_SERVER/api/workflows/runs/<engine>/<run id>/waits/plan"
```

`GET /api/workflows/runs?entity=<ref>&status=waiting` lists only the waiting runs.

- **The engine checks again** with the run's details, so a policy can stop people from approving their own runs.
- **The audit trail has who decided** (`workflow.run.decide`, correlated by the run's id). It is written before the engine decides. The engine sees only the plugin that called it.
- **The run lists its approvals:** each step, the decision, when, the values given and a rejection's reason.
- **kigumi keeps nothing of the wait.** A run that was stopped or decided in the engine is no longer waiting, and the answer is an error saying so. Whether a wait expires is up to the engine.

## Triggers

A Workflow's `spec.triggers` start its runs when something changes: a push, a pull request, a tag, an image, another Workflow's run or a tool's event. [Triggers](docs/triggers.md) shows how to write them. This section is what you set up once.

**1. Install what hears of the changes:**

| Change | Plugin | Permission |
|---|---|---|
| Pushes, pull requests, tags | [scm](../scm/README.md) | `scm.event.read` |
| Images | [registry](../registry/README.md) | `registry.event.read` |
| Tools' events | [event-intake](../event-intake/README.md) | `cdevents.event.read` |

**2. Let the plugin act as service accounts,** which the runs start as:

```yaml
plugins:
  - name: workflows
    run: ./kigumi-plugins/workflows/bin/workflows
    assumeServiceAccounts: true
```

**3. Grant the plugin the events.** It reads them as itself. With [permission-rbac](../permission-rbac/README.md):

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: workflows-read-changes}
spec:
  rules:
    - effect: allow
      plugins: [workflows]
      permissions: [scm.event.read, registry.event.read, cdevents.event.read]
```

**4. On a closed catalog, grant it the entities it reads:** the Workflows, their owners, the service accounts and the Repositories.

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: workflows-reads-triggers}
spec:
  role: plugin-reader          # a Role with catalog.entity.read
  plugins: [workflows]
  resources: {types: [catalog-entity], kinds: [workflow, group, user, serviceaccount, repository]}
```

What the plugin can't read is hidden from it. The Workflow then has the condition `TriggersReady` at false, with the reason.

### Argo Events and other forwarders

The scm plugin takes a git host's webhooks directly, or from Argo Events, Tekton Triggers or any other forwarder. The same holds for the registry plugin.

Define each trigger in one place. Let a forwarder only pass the webhooks on, with no filters and nothing it starts itself. The branches, paths and runs belong in `spec.triggers`. kigumi doesn't replace an event bus.

### See whether it works

The plugin's conditions on the Status page:

| Condition | Whether it reads |
|---|---|
| `RepositoryEvents` | The scm plugin's events |
| `ImageEvents` | The registry plugin's events |
| `DeliveryEvents` | The events tools send |

Each has the reason `NotInstalled` without its plugin. For one trigger, open the Workflow's **Triggers** tab, or see [why a change started nothing](docs/triggers.md#why-a-change-started-nothing).

## Notifications

With `notify.v1`, a Workflow's owners hear when a pull request from a fork waits for approval (topic `fork-pull-request-waiting`). Without it, the Triggers tab and its badge still show it.

The engine tells people how runs ended and which ones wait. See its README, such as [workflow-dagu's](../workflow-dagu/README.md#notifications).

## In a scorecard

A [scorecard](../scorecards/README.md) can ask how the runs for an entity went, on every engine:

| Fact | Value |
|---|---|
| `facts.runs.lastStartedAt` | When a run for it last started |
| `facts.runs.lastSucceededAt` | When a run for it last succeeded |
| `facts.runs.lastFailed` | Whether the latest run that ended has failed |

They are for systems, components, instances, resources, APIs, repositories and Workflows. They are `null` when there is no run. Engines delete old runs, so "no run" means none that is kept. A run for an instance doesn't count for its component.

This check passes when the last run didn't fail:

```yaml
expression: facts.runs.lastFailed == null || !facts.runs.lastFailed
```

The plugin reads the runs as itself, so grant it what it reads:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: workflows-reads-runs}
spec:
  rules:
    - effect: allow
      plugins: [workflows]
      permissions: [catalog.entity.read, workflow.run.read]
      resources: {types: [catalog-entity], kinds: [system, component, instance, resource, api, repository, workflow]}
```

Without the grant, the facts are unknown. With it, everyone who can read an entity sees its facts in scorecards, even if they can't see its runs.

## Checks

The plugin checks every Workflow in the catalog. A mistake that would leave a form field empty shows on the Workflow's page and in `kigumi catalog validate --server`. [Checks](docs/checks.md) lists the problems.

## Permissions

The plugin declares three:

| Permission | Allows |
|---|---|
| `workflows.field.use` | Picking an entity for a field that [requires it](docs/forms.md#only-what-the-user-may-use) |
| `workflows.fork-pull-request.start` | Approving runs for a [pull request from a fork](docs/triggers.md#pull-requests-from-forks) |
| `workflows.gate.use` | Asking a Workflow's [run gate](docs/run-gate.md) |

Starting, seeing and acting on runs needs `workflow.v1`'s permissions, which each engine checks. [workflow-dagu](../workflow-dagu/README.md#permissions) lists them.

## Audit events

Each decision about a [pull request from a fork](docs/triggers.md#pull-requests-from-forks) is in the audit trail:

| Type | When |
|---|---|
| `workflows.fork_pull_request.approve` | Someone approved its runs |
| `workflows.fork_pull_request.deny` | Someone refused them |

## Configuration

| Key | Default | Description |
|---|---|---|
| `categories` | none | Sections of the [Workflows page](#categories), in order: `type` and `title` |
| `entityTab.match` | no tab | The entities with the [Workflows tab](#workflows-on-entity-pages) |
| `runs.match` | `{kinds: [component, workflow]}` | The entities with the [runs](#runs) card and tab |

Both matches are [entity selectors](../../kigumi/docs/catalog-entities/selectors.md). One with `not` needs a catalog that applies `not`; with an older catalog, the tab or card is left out.

## Metrics

Core adds these to `/_kigumi/metrics`, with `plugin="workflows"` ([operations](../../kigumi/docs/operations/metrics.md)):

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `workflows_gate_answers_total` | counter | `reason` (`StartedInKigumi`, `Allowed`, `Suspended`, `Denied`, `SecretsUnusable`) | Run gate answers. A rise in `Denied` or `Suspended` is runs being skipped |
| `workflows_gate_errors_total` | counter | `cause` (`catalog`, `engine`, `permission`, `secrets`) | Gate questions it couldn't answer, by what failed. The runs go by their `--on-error` |
| `workflows_trigger_decisions_total` | counter | `reason` (see [the reasons](docs/triggers.md#why-a-change-started-nothing)) | What triggers decided. A rise in a failed reason, such as `AccountNotAllowed` or `StartFailed`, is runs that should have started |
| `workflows_trigger_events_missed_total` | counter | | Times changes were missed, as their plugin no longer kept them. Start those runs by hand |
| `workflows_trigger_statuses_total` | counter | `result` (`reported`, `failed`) | Commit statuses reported to the git host. A rise in `failed` is checks missing on pull requests |
| `workflows_trigger_lag_seconds` | histogram | | Seconds from a change being published to the triggers deciding about it |

## Development

```sh
make build
make test
```
