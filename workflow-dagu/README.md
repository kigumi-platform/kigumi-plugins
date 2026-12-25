# workflow-dagu

Runs kigumi workflows on [Dagu](https://github.com/dagucloud/dagu). People start them from the [workflows](../workflows/README.md) plugin. This plugin turns a Dagu DAG into a form, starts the run and shows how it goes.

- **Forms from DAG params:** a param's type, title, choices, default and limits become a form field. Values are checked before Dagu gets them.
- **Runs on entity pages:** each run is found on the right entity, with its steps, outputs, logs and actions.
- **Schedules:** a DAG's `schedule` and next runs show on the Workflow, as Dagu works them out. Change them in the DAG file.
- **Pausing and approvals** stay in Dagu. kigumi shows them, and [approves or rejects](docs/writing-dags.md#ask-for-an-approval) through Dagu.
- **Live updates,** and [notifications](#notifications) when a run ends or waits.
- **Permission checks** on every start and every action.

## Quick start

Give the plugin Dagu's address and a file with an API key:

```yaml
plugins:
  - name: workflow-dagu
    run: ./kigumi-plugins/workflow-dagu/bin/workflow-dagu
    config:
      url: http://dagu.internal:8080
      tokenFile: /etc/kigumi/dagu-workflow-token
      labels:
        workflow: "{name}"
```

The key needs Dagu's `operator` role, or `developer` to delete runs too.

Then name a DAG in a `Workflow`:

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata: {name: restart-service}
spec:
  owner: platform
  engine: workflow-dagu
  workflow: restart-service        # the DAG
```

The DAG's params are the form:

```yaml
# restart-service.yaml, in Dagu's DAGs folder
params:
  - name: ENV
    type: string
    title: Environment
    enum: [dev, staging, prod]
    default: dev
    required: true
  - name: REPLICAS
    type: integer
    minimum: 1
    maximum: 9
    default: 2
```

> [!WARNING]
> Dagu keeps params in its run history. Don't ask for secrets in a form.

## Guides

| You want to | Read |
|---|---|
| Write a DAG: labels, templates, approvals, the run gate | [Writing DAGs](docs/writing-dags.md) |
| Show runs on the right entities, and know what a run shows | [Runs](docs/runs.md) |
| Decide who may start, see and approve runs | [Permissions in detail](docs/permissions.md) |
| Understand a problem shown on a Workflow | [Checks](docs/checks.md) |

To run two Dagus, such as production and staging, add the plugin twice with different names. Give each a `title` in `kigumi.yml`, such as `Dagu (prod)`. Forms and runs show that name.

## Show runs on entity pages

Runs show on components unless you choose others. This also shows them on Workflows:

```yaml
config:
  labels:
    workflow: "{name}"
  entityLabels:
    service: "{name}"                # a component's runs have this label in Dagu
  match: {kinds: [component, workflow]}
```

[Runs](docs/runs.md#which-runs-an-entity-has) explains the labels.

## Pausing

Pause a workflow in Dagu: suspend its DAG in Dagu's UI or API. kigumi has no pause of its own.

- The Workflow's page and its Triggers tab show it as paused, with a link to the DAG.
- Its schedule starts nothing. The Workflow's own [triggers](../workflows/docs/triggers.md) start nothing either, with the reason `Paused`.
- The Workflow's team is told when it is paused or resumed.

## Status of a Workflow

These conditions show on a Workflow's catalog page:

| Condition | Reasons |
|---|---|
| `Ready` | `Found`, `NotFound` (Dagu has no such DAG) or `EngineUnavailable` |
| `Scheduled` | `Active` or `Paused`, for a DAG with a schedule |
| `Labeled` | `Matched` or `MissingLabels`: whether [scheduled runs](docs/runs.md#scheduled-runs) show on their entities |
| `Suspend` | `Enforced` or `NotGated`: whether [`spec.suspend`](docs/runs.md#suspended-workflows) has an effect |
| `LastRun` | `Succeeded`, `Failed`, `Cancelled` or `Skipped`, with the run and when |

They are read at each change and every minute. `LastRun` needs a data directory, which core gives every plugin it runs.

On the Status page, the plugin's own condition `DaguReachable` tells whether Dagu answers.

## Notifications

With [notifications](../notifications/README.md) installed, the plugin tells people how runs ended and which ones wait:

| Topic | Severity | When |
|---|---|---|
| `run-failed` | warning | The run failed, or some of its steps did |
| `run-recovered` | info | The DAG succeeded after its last run failed |
| `run-succeeded` | info | The run succeeded |
| `run-cancelled` | info | Someone stopped the run, or rejected it |
| `run-waiting` | warning | The run waits for approval. Once for each wait. |
| `trigger-changed` | info | The DAG was paused or resumed in Dagu |

### Who is told

**The person who started the run in kigumi** hears of every outcome. They can turn topics off in their settings. `notify.starter: false` turns this off for everyone.

**The Workflow's team** hears of failures and recoveries. A Workflow can choose other people and outcomes:

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: receipts-backup
  annotations:
    kigumi/notify: dev, user:carol, group:infra/sre   # default: spec.owner
    kigumi/notify-on: failed, recovered               # default
spec:
  owner: dev
  engine: workflow-dagu
  workflow: receipts-backup
```

- **`kigumi/notify`:** groups and users, separated by commas. A bare name is a group in the Workflow's namespace.
- **`kigumi/notify-on`:** `failed`, `recovered`, `succeeded`, `cancelled`, or `finished` for all. `succeeded` includes recoveries.
- **`run-waiting` and `trigger-changed`** always go to the team, and only to the team.

When several Workflows use one DAG, a run started from one tells only that Workflow's team. A run started in Dagu, such as on a schedule, tells all of them. A run of a DAG that no Workflow uses tells nobody, unless someone started it in kigumi.

The message has the Workflow's title, the outcome, who started it, how long it took and a link to the run. People can silence by the labels `workflow`, `dag` and `status`, and by the run's own labels, such as `env`.

### Each run once

The plugin remembers which runs it told of, in `watched-runs.json` in its data directory. A restart neither repeats nor misses one. Without a data directory it tells of none.

- **When notifications are down,** it tries again at the next check. Runs are told in the order they finished, so later ones wait. One that is refused for good is logged and skipped.
- **After a restart,** runs wait up to two minutes for the catalog to read all its sources, so the right team is told.
- **Old runs are left out:** ones that started longer ago than `notify.lookback`, and ones that finished before notifications were installed.

## Permissions

Each call is checked on the entity:

| Permission | Allows |
|---|---|
| `workflow.run.start` | Starting a run of a Workflow, Retry and Run again |
| `workflow.run.read` | Seeing the runs of an entity |
| `workflow.log.read` | Reading a run's logs |
| `workflow.run.stop` | Stop and Cancel |
| `workflow.run.delete` | Delete |
| `workflow.wait.use` | Approving and rejecting |

With [permission-rbac](../permission-rbac/README.md), a role for people who run workflows:

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: workflow-operator}
spec:
  permissions: ["workflow.*.read", workflow.run.start, workflow.run.stop]
```

A user sees only the actions they may take. A run of an entity they can't see is not found, the same as one that doesn't exist. [Permissions in detail](docs/permissions.md) has what a policy can use, such as for a change freeze.

> [!IMPORTANT]
> Anyone who can approve or start runs in Dagu itself skips kigumi's permissions and audit trail. In production, give people only Dagu's viewer role, or no access.

## Configuration

| Key | Default | Description |
|---|---|---|
| `url` | required | Dagu's base URL |
| `tokenFile` | none | File with a Dagu API key. Read on every call, so you can replace it in place |
| `externalUrl` | `url` | Dagu's address for users, when it differs |
| `labels` | none | Labels added to every run, 1 to 10. See [Run labels](docs/writing-dags.md#run-labels) |
| `entityLabels` | none | The labels an entity's runs are found by, up to 10. See [Which runs an entity has](docs/runs.md#which-runs-an-entity-has) |
| `kindLabels` | none | The same for one kind, in place of `entityLabels`. The kind is in lowercase, and never `workflow` |
| `labelsAnnotation` | `kigumi/labels.<plugin name>` | The annotation for [an entity the rule does not fit](docs/runs.md#an-entity-the-rule-does-not-fit). Any key outside `kigumi/`, or another `kigumi/labels.<name>` |
| `match` | `{kinds: [component]}` | The entities whose runs show, an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors) |
| `refresh` | `15s` | How often pages may ask again for runs, `1s` to `1h`. `0s` here or in `runningRefresh` leaves the hint out |
| `runningRefresh` | `5s` | The same while a run is queued, waiting or running |
| `notify` | | [Notifications](#notifications) |
| `notify.interval` | `30s` | How often Dagu is asked for finished runs, `5s` to `10m` |
| `notify.lookback` | `24h` | Runs that started longer ago are not told of, `1h` to `168h` |
| `notify.starter` | `true` | Tell the person who started a run how it ended |

What `match` takes:

| Key | |
|---|---|
| `match.kinds`, `match.types`, `match.lifecycles`, `match.namespaces`, `match.names`, `match.tags` | As in any entity selector |
| `match.labels`, `match.annotations`, `match.fields`, `match.relations` | As in any entity selector |
| `match.owners`, `match.systems`, `match.environments`, `match.not` | As in any entity selector. `me` and `my-groups` select nothing, as there is no user to ask for |
| `match.within`, `match.tiers`, `match.problems` | Asked of the catalog, as the plugin and not as the user. While it can't answer, the match selects nothing |
| `match.groupDepth` | Selects nothing |
| `match.filter` | Not supported: the plugin refuses the config |

## Metrics

The plugin serves [the SDK's metrics](../sdk/README.md#the-sdks-metrics), and none of its own. The useful ones:

- **Runs:** `workflow_runs_started_total`, `workflow_runs_finished_total`, `workflow_run_duration_seconds` and `workflow_runs_active`. They include runs that Dagu's schedule started. A run skipped by its precondition counts as `skipped`.
- **Calls to Dagu:** `http_client_request_duration_seconds`, with Dagu's address in `server_address`.

Runs from before the plugin started aren't counted.

## Development

```sh
make build
make test
```

Dagu is GPL-3.0. This plugin only calls its HTTP API.
