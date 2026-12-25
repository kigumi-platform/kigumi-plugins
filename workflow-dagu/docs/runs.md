# Runs

How the plugin finds the runs of an entity, and what it shows of them. The [workflows](../../workflows/README.md#runs) plugin puts them on pages.

## Which runs an entity has

**A Workflow** has all the runs of its DAG, also those Dagu started on a schedule.

**Any other entity** has the runs with its labels in Dagu. The config says which labels:

```yaml
config:
  entityLabels:
    service: "{name}"                    # component payments: runs labelled service=payments
  kindLabels:
    instance: {service: "{name}", env: "{spec.environment|name}"}
  match: {kinds: [component, instance, workflow]}
```

| Key | What it does |
|---|---|
| `entityLabels` | The labels for every kind |
| `kindLabels` | Other labels for one kind, in place of `entityLabels` |
| `match` | The entities that have runs here. Default: components. |

A run must have all of the labels. They are [templates](../../guides/expressions.md#templates) of the entity's fields. A label with a field the entity doesn't have is left out, and an entity left with no labels has no runs.

**Keep `match` narrow.** `{name}` fits anything with that name. If groups matched too, a group named `payments` would show the runs of the component `payments`.

A run started in kigumi for an entity [gets these labels by itself](writing-dags.md#where-labels-come-from).

### Scheduled runs

A run that Dagu's schedule starts has only the DAG's own `labels`. Add the entity's labels there:

```yaml
# receipts-backup.yaml
labels: [service=receipts-db-prod, env=prod]
```

Without them, the run shows on no entity's page and counts as no deployment. When a Workflow's `spec.targets` give `names`, the plugin compares the DAG's labels with those entities' labels. The condition `Labeled` on the Workflow then shows what is missing. Targets by kind, type or pattern aren't compared.

### Instances on their component's page

A component can also show the runs of its instances. Give both the same label:

```yaml
config:
  kindLabels:
    component: {component: "{name}"}
```

Runs then need that label besides the instance's own:

- **Started on an instance,** the run has it already, from `spec.instanceOf`.
- **Started another way,** the Workflow sets it: `component: "{entities.SERVICE.spec.instanceOf|name}"`.
- **Started by Dagu's schedule,** the DAG has it: `labels: [service=receipts-prod, component=receipts]`.

### An entity the rule does not fit

An entity can have another name in Dagu. Give its own values in an annotation:

```yaml
kind: Instance
metadata:
  name: receipts-prod
  annotations:
    kigumi/labels.workflow-dagu: service=legacy-receipts
```

- Separate several `key=value` pairs with commas.
- It replaces only the keys it names. They must be labels that its kind's runs are found by.
- It counts everywhere: for finding runs, for the labels of new runs, and for deployments.
- With a mistake in it, the entity's runs can't be listed and none can start. [Checks](checks.md) shows it.

The annotation is `kigumi/labels.` and the plugin's name in `kigumi.yml`. `labelsAnnotation` changes it.

## What a run shows

### Status

| Dagu | kigumi |
|---|---|
| not started, queued | `queued` |
| running, retrying | `running` |
| waiting | `waiting` |
| succeeded | `succeeded` |
| failed, partially succeeded | `failed` |
| aborted, cancelled, rejected | `cancelled` |

Dagu's own word shows as well where it differs, such as "partially succeeded". A status the plugin doesn't have shows as `failed`, with Dagu's word, and is logged once.

### Trigger

How the run started: `manual`, `schedule` (also Dagu's catch-up), `retry`, `rerun`, `api` (a webhook), `repository` (a [trigger](../../workflows/docs/triggers.md)) or `other`.

### Whose run it is

A run's **Workflow** is the one it was started from. For a run that Dagu started, it is the Workflow that uses the DAG, if only one does. A run's **entity** is the one it was started for in kigumi.

### Actions

| Action | When |
|---|---|
| Stop | It runs or waits |
| Cancel | It is queued |
| Retry | It failed, was stopped or was rejected. It runs again with the same id. |
| Run again | It has finished. A new run starts with the same params. |
| Delete | It has finished |

Run again uses the DAG as it was for that run, or as its file is now (`current` in the API). Users see only the actions they may take.

### Steps and logs

- **A step** has its status, times, error, outputs, commands and preconditions. Paths on Dagu's host and executor settings are left out.
- **Runs that a step starts** are listed by DAG and id. Open them in Dagu.
- **Logs** come 1,000 lines at a time, each line cut at 16 KiB. A download has at most 8 MiB. The run's own log has no stderr.
- **Params:** if a value has a space, all params show as one line, as Dagu doesn't quote them.

## Skipped runs

A run whose precondition isn't met doesn't start, such as when [the run gate](writing-dags.md#ask-the-run-gate) says no. It shows as `cancelled` with the label `skipped`, and with the precondition's error. Nobody is told that it finished. The Workflow's `LastRun` is `Skipped`.

Dagu calls such a run aborted, the same as one that someone stopped. The plugin reads each aborted run's details to tell them apart. In a long list of old runs, some can show as aborted until the next look: at most 20 are read for one list, within 2 seconds.

## Suspended Workflows

A Workflow's [`spec.suspend`](../../workflows/docs/run-gate.md#suspend-a-schedule) works only when the DAG asks the run gate. The plugin looks for that in the DAG's preconditions. A suspended Workflow with a schedule has the condition `Suspend`:

| Reason | Meaning |
|---|---|
| `Enforced` | The DAG asks the gate about this Workflow |
| `NotGated` | It doesn't, so the suspend has no effect. A warning. |

## Links to runs

After a start, the user gets a link to the run on the first of these that shows it:

1. The **Runs** tab of the entity it was started from. The run must have all of the entity's labels.
2. The **Runs** tab of the Workflow. Runs show there when both `match` here and the workflows plugin's `runs.match` have `workflow`.
3. Dagu.

## Live updates

The plugin asks Dagu for its runs every 2 seconds while one is going, and every 15 seconds otherwise. It asks once, however many people look. When a run changes, pages that show it update.

The change goes to the people likely to be looking: who started the run, the Workflow's team (`kigumi/notify`, else its owner) and the entity's owner. Others see it at their page's next poll. The event has no details of the run, so it shows nothing to people without permission.

## For people who write plugins

The plugin provides [`workflow.v1`](../../../kigumi/spec/capabilities/workflow.v1/openapi.yml). What is special here:

| Event | For |
|---|---|
| `workflow.run.changed.v1` | Plugins. Once for each change, about the entity the run was started for, else its Workflow. Never params or logs. |
| `<plugin>.run.changed.v1` | Browsers. Once for the Workflow and once for the entity. |
| `<plugin>.trigger.changed.v1` | Browsers. A schedule was paused or resumed in Dagu. |

Subscribe to `workflow.run.changed.v1` to hear of the runs of every engine. [deployment-source-workflows](../../deployment-source-workflows/README.md) does.

- **Run ids** are `<DAG name>~<Dagu run id>`. Each half has letters, digits, `_`, `.` and `-`, up to 128. A run whose name or id doesn't fit is left out of lists.
- **`listRuns` filters:** `workflow` takes at most 20 refs, and `params` at most 10 names. Anything else is `400 bad_filter`. A param's value loses its quotes.
- **For an entity outside `match`,** the list of runs is empty, and every other call is a 404.
