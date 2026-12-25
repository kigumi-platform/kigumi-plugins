# workflow-dagu

Runs kigumi workflows on [Dagu](https://github.com/dagucloud/dagu). People start them from the [workflows](../workflows/README.md) plugin; this plugin turns a Dagu DAG into a form, starts the run, and shows and acts on the runs of catalog entities.

## Features

- **Forms from DAG params:** types, titles, descriptions, choices, defaults and limits become form fields.
- **Validation before start:** values are checked before Dagu gets them, and Dagu checks them again.
- **Labels on every run,** from the workflow and from admin config, so each run is found on the right entity.
- **Runs of an entity:** its runs, newest first, one run with its steps, outputs and logs, and stop, cancel, retry, run again and delete, as [workflow.v1](#runs) answers them.
- **Permission checked** on every start and every action.
- **Engine named:** the workflow's page says it runs on Dagu, linked to the DAG in Dagu (`externalUrl`). Running two, such as prod and staging, give each a `title` in `kigumi.yml`, such as `Dagu (prod)`, and that is the name shown.
- **Schedule shown:** a DAG's `schedule` is the workflow's trigger, with its crons, zone and next runs as Dagu works them out. One-off and calendar entries are told in words. Change the schedule in the DAG file.
- **Pausing is Dagu's:** suspend a DAG in Dagu. kigumi reads it and offers no pause of its own (see [Pausing](#pausing)).
- **Approvals are Dagu's:** a step with an `approval` gate makes its run wait. kigumi shows the wait and approves or rejects it through Dagu (see [Approvals](#approvals)).
- **Live runs:** runs that are queued, start, wait, finish or are deleted are published through core's event hub, so the Runs tab and a run's dialog update at once (see [Live runs](#live-runs)).
- **Notifications of finished runs** to who started them and the Workflow's team, through [notifications](../notifications/README.md).
- **Status on the workflow's page** (`entity-status.v1`): `Ready` (Dagu has its DAG, `NotFound`, or `EngineUnavailable`), `Scheduled` (`Active`, or `Paused` while Dagu has the DAG suspended, for a DAG with a schedule), `Labeled` (`Matched` or `MissingLabels`, a warning, for a scheduled DAG of a Workflow whose `spec.targets` name entities: whether the runs its schedule starts carry the labels those entities' runs are found by; see [Scheduled runs](#scheduled-runs)), read again at each change, every minute, and at once when a call finds Dagu gone or back (sooner, too, while Dagu cannot be asked); and `LastRun` (`Succeeded`, `Failed` or `Cancelled`, with the run and when), as finished runs are seen (with a data directory).
- **Checks** of the Workflows it runs, on their catalog pages and in `kigumi catalog validate --server`: see [Checks](#checks).

## Quick start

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

A `Workflow` with `engine: workflow-dagu` names a DAG in `workflow`. The DAG's params are the form:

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

## Run labels

A run started for an entity first gets the labels that entity's runs are found by (`kindLabels` for its kind, else `entityLabels`), and for an instance also those of what it is an instance of (`spec.instanceOf`, read as the user starting it), so the run shows on both pages and counts as their deployment without the Workflow saying so; the instance's own win on the same key. Then it gets the workflow's `spec.labels`, then the labels from config. Each wins over those before on the same key, so admins have the final say. `spec.labels` is for labels beyond those. `started-by` is always set to who started it, and `kigumi-workflow` to the Workflow, as `namespace/name`; neither can be configured.

```yaml
kind: Workflow
spec:
  labels:
    service: "{values.SERVICE}"
    env: prod
```

Label values are [templates](../guides/expressions.md#templates) of the Workflow entity's fields, and here may also name `{values.<field>}`, what the form gave a field, and `{entities.<field>.<path>}`, a field of the entity an entity field holds, read when the run starts as the user starting it sees it (`system: "{entities.SERVICE.spec.system|name}"`). Dagu lowercases label values, so the plugin does too. A label whose value is missing is left out. Dagu label values take no `:`, so a field that holds an entity ref (`spec.owner`, an entity field's `{values.X}`, `{entities.X.spec.system}`, as the kinds' schemas say) needs a pipe that takes a part of it, such as `|name`; a Workflow label without one is an error (see Validation), and a configured label (`labels`, `entityLabels`, `kindLabels`) without one is refused at start.

## Picker fields

A Workflow's [picker fields](../workflows/README.md#picker-fields) take what a picker offers. Before a run starts, and before a retry or rerun, the plugin asks the field's picker to name each value (`picker.v1` lookup), as the user:

- A value the picker answers missing, or can't be picked, refuses the run with the field's problem.
- A picker that can't answer, or that can't name values (no lookup), refuses it too (`502`): a value is never sent to Dagu unchecked.
- A value with a space is refused: Dagu gives params back unquoted, so a retry couldn't read it again.
- The DAG's param must be text, and each field in `depends` must be a DAG param.

The plugin declares `picker.v1` as optional for these calls.

## Run params

A DAG can be told about its run by declaring params with these names. The plugin fills them when it starts the run, whatever the form sent, and leaves them out of the form:

| Param | Value |
|---|---|
| `KIGUMI_STARTED_BY` | The user who started the run, such as `user:default/alice` |
| `KIGUMI_WORKFLOW` | The Workflow entity, such as `workflow:default/new-service` |
| `KIGUMI_ENTITY` | The entity the run was started from, such as `component:default/payments`; `""` when none |
| `KIGUMI_VALUES` | Every field's value as one JSON object, with the form's types and the defaults of fields left empty, such as `{"NAME":"payments","REPLICAS":2,"PUBLIC":false}` |
| `KIGUMI_TRIGGER` | For a run a Workflow's trigger started, what the run is told of what started it, as one JSON object: for a repository change the ref, the commits, the files matched and the pull request, for a delivery event its [fields](../workflows/README.md#event-triggers), such as `{"trigger":"build-on-main","ref":"refs/heads/main","after":"9f1c…"}`; `{}` for any other run. Only the trigger's service account can start such a run; its trigger is `repository` and it has the label `kigumi-trigger` |
| `TRACEPARENT` | The W3C traceparent of the request that started the run, such as `00-4bf9…4736-00f0…02b7-01`; `""` when it came in no trace |

Declare them as strings with `default: ""` and not `required`; a DAG that declares none is sent none (Dagu refuses params a DAG does not declare). Dagu's own `DAG_RUN_ID` names the run.

`TRACEPARENT` is OpenTelemetry's name for a trace carried in the environment, which OpenTelemetry-aware tools read by themselves, so a step's spans join the trace of the request that started the run, next to kigumi's and the plugin's. Dagu passes params to steps as environment variables. A DAG with Dagu's own tracing on (`otel:`) gives each step its own step span's `TRACEPARENT` instead (Dagu's trace context projection), so its steps are in Dagu's trace; whether Dagu continues the param's trace in its run span is Dagu's to say, so look at both in the collector. Runs started by Dagu itself, such as on a schedule, have no request and so no trace.

A template that creates an entity can record where it came from, and the catalog shows it on the entity's Metadata card as **Created by** and **Created with**, linked when the catalog has them:

```yaml
params:
  - name: KIGUMI_STARTED_BY
    type: string
    default: ""
  - name: KIGUMI_WORKFLOW
    type: string
    default: ""
steps:
  - name: register
    script: |
      cat > "${CATALOG_DIR}/${NAME}.yaml" <<EOF
      apiVersion: kigumi/v1
      kind: Component
      metadata:
        name: ${NAME}
        annotations:
          kigumi/created-by: "${KIGUMI_STARTED_BY}"
          kigumi/created-with: "${KIGUMI_WORKFLOW}"
      EOF
```

The annotations are what the file says, for people to read: anyone who can edit the file can change them. The run itself, in Dagu with its `started-by` label, is the record. Who looks after the entity is its `spec.owner`, not who created it.

## Templates

kigumi does not render templates and has no template format of its own: a step of the DAG runs whatever tool your teams use, such as [gomplate](https://docs.gomplate.ca), cookiecutter, copier or Helm, and puts what it writes where it belongs, in a new repository, a pull request or a directory. Steps see each field as an environment variable of its name, and a step that renders every field reads `KIGUMI_VALUES`, so a field added to the form reaches the template without a change to the DAG.

With gomplate, which renders a directory of Go templates with the values as `.values`:

```yaml
params:
  - name: NAME
    type: string
    required: true
  - name: KIGUMI_VALUES
    type: string
    default: ""
  - name: KIGUMI_STARTED_BY
    type: string
    default: ""
  - name: KIGUMI_WORKFLOW
    type: string
    default: ""
steps:
  - name: render
    script: |
      gomplate --input-dir templates/service --output-dir "out/${NAME}" \
        -c 'values=env:///KIGUMI_VALUES?type=application/json'
```

```yaml
# templates/service/catalog-info.yaml
apiVersion: kigumi/v1
kind: Component
metadata:
  name: {{ .values.NAME }}
  annotations:
    kigumi/created-by: {{ getenv "KIGUMI_STARTED_BY" | data.ToJSON }}
    kigumi/created-with: {{ getenv "KIGUMI_WORKFLOW" | data.ToJSON }}
spec:
  type: service
  owner: dev
```

With cookiecutter, the step hands it the fields it needs: `cookiecutter --no-input templates/service name="$NAME"`.

What the run writes reaches the catalog as any other file does: put a `catalog-info.yaml` where a catalog source reads, such as the new repository, and the entity appears once the source reads it. A step can check it first with `kigumi catalog validate`, which fails on what the catalog would not load, so a broken template fails the run instead of the catalog. The [demo](../examples/demo)'s `create-service` renders `examples/demo/templates/service` this way.

## Runs

Runs are seen through an entity, found by Dagu labels. A Workflow's runs are the runs of its DAG, `spec.workflow`, found by Dagu's name filter, so runs Dagu started itself, such as on its schedule, show too. They are not found by labels: a Workflow in another namespace, or one that runs another DAG, could share them. A Workflow with no valid `spec.workflow` has no runs. Any other entity's runs are found by `entityLabels`, or by `kindLabels` for its kind, templates of that entity's fields such as `service: "{name}"`; they read the entity's fields only, as there are no form values to read when runs are looked up. An entity with none of the fields a label needs has no runs, and Dagu is not asked, as an empty filter would list every run.

Only entities that `match` selects have runs here, components unless set. A template such as `{name}` finds the runs of whatever entity has that name, so without `match` a group or user named like a component would show that component's runs. For an entity outside `match`, the list of runs is empty and every other run call is not found. A Workflow is selected by `match` like any entity, and must also have `engine` set to this plugin; to show Workflow runs, include its kind:

```yaml
config:
  labels:
    workflow: "{name}"
  entityLabels:
    service: "{name}"
  match: {kinds: [component, workflow]}
```

**Whose run it is.** A run's `workflow` is the Workflow it was started from, by the `kigumi-workflow` label; a run Dagu started itself, such as on its schedule, is the Workflow's that runs its DAG, when only one does (two Workflows that run one DAG leave it out, as which one's it is cannot be told). A run's `entity` is the entity it was started for in kigumi, by the plugin's own `kigumi-entity` label: whose run it is, as kigumi started it, which a deployment source takes over the entity's labels. listRuns takes `workflow` (at most 20 refs) for only those Workflows' runs, narrowed by Dagu's name filter when they run one DAG, and `params` (at most 10 names) for those params of each run, read from the run's details when Dagu's list leaves them out; a value in quotes loses them. Anything else is `400 bad_filter`.

**Instances.** A component's Runs tab can show the runs of its instances, where it runs, as well as its own: give the component kind a label of its own, `kindLabels: {component: {component: "{name}"}}`, and have each run carry it besides the instance's. A Workflow started for an instance labels it from the instance, `component: "{entities.SERVICE.spec.instanceOf|name}"`; a DAG Dagu starts itself names it among its labels, `labels: [service=receipts-prod, component=receipts]`. One label finds them, as Dagu's label filter needs every label it is given, so the tab pages and finds a run as any other.

**Run ids** are `<DAG name>~<Dagu run id>`, each half letters, digits, `_`, `.` and `-`, so one id fits a path segment. Anything else is not found, as a run of another entity is. A run whose DAG name or id does not fit is left out of lists.

**Status.** Dagu's statuses are told as workflow.v1's: not started and queued as `queued`; waiting (an approval) as `waiting`; running and retrying as `running`; succeeded; failed, rejected and partially succeeded as `failed`; aborted and cancelled as `cancelled`. The run's `statusLabel` keeps Dagu's word where it differs, such as "partially succeeded". A status this plugin does not know is `failed` with Dagu's word as its label, and is logged once. A run's title is its DAG's name, and its `trigger` is how Dagu says it started: manual, schedule (also catchup), retry, rerun, api (webhook) or other.

**Actions.** A run lists the actions its state allows and the user's permissions cover: stop while it runs or waits, cancel while it is queued, retry once it failed or was aborted, and run again and delete once it has finished. Retry runs it again under the same run id; run again starts a new run with the same params, of the DAG as it was for that run, or as its file is now with `current`. An action the state does not allow is refused (409) before Dagu is asked.

**Steps.** Each step has its status, times, error, what it waits for and whether it has outputs. Its commands, script, output variable, preconditions, timeout, and the DAG a call step runs with its params are in `detail`; paths on Dagu's host and executor settings are not passed on. A call step's sub-runs are listed in `detail` by DAG name and run id (Sub-run); they are opened in Dagu, not here. The run's params are shown as Dagu reports them, one line of `NAME=value` pairs: when a value has a space, the pairs cannot be told apart, and the line is the one param `params`.

**Logs.** A page is at most 1000 lines, each cut at 16 KiB, from a line number counted from 0, or the end of the log without one. The plugin asks Dagu for exactly that page, never the whole log. A download is the whole log as text, at most 8 MiB of it. The run's own log has no stderr.

**Refresh.** `refresh` and `runningRefresh` are how often a caller may poll again, in lists and run details. With `0s` for either, the hint is left out.

## Live runs

One watcher asks Dagu for its runs, every 2 seconds while one is queued, waiting or running and every 15 seconds otherwise, for every browser at once. Each run that changed is published as `workflow-dagu.run.changed.v1` (`<name>.run.changed.v1` under another name), once with its Workflow as subject and once with the entity it was started for, which a run started in kigumi carries in the label `kigumi-entity` (the plugin's own, like `started-by`). Each goes to who is likely watching: who started the run, the Workflow's team (`kigumi/notify`, else its owner) and the entity's owner. Browsers hear it without data and ask for the runs again, so what they see stays behind its permission; anyone else sees the change at the next poll, every minute while events arrive and as `refresh` says otherwise. A run that finished has the finished runs told of at once, so notifications and `LastRun` follow in seconds, not at the next `notify.interval`. A schedule paused or resumed, in kigumi or in Dagu, is published as `workflow-dagu.trigger.changed.v1` for each Workflow that runs the DAG, to its team.

For plugins, each run that changed is also published once as workflow.v1's own `workflow.run.changed.v1`, whoever watches, even a run of Dagu's schedule nobody owns: its subject is the entity the run was started for, else its Workflow, and its data names the run, its Workflows, that entity and who started it, never its params or logs. A plugin that keeps anything about runs, such as [deployment-source-workflows](../deployment-source-workflows/README.md), subscribes to it once and hears every engine.

## Metrics

The plugin serves [the SDK's metrics](../sdk/README.md#the-sdks-metrics) at `GET /_kigumi/metrics`, and no metrics of its own. Among them are the runs any workflow.v1 engine counts, from what the live-runs watcher sees, so runs Dagu's schedule started outside kigumi count too: `workflow_runs_started_total` by trigger, `workflow_runs_finished_total` by result (a run its precondition skipped is `skipped`, not `cancelled`), `workflow_run_duration_seconds` and `workflow_runs_active`. They start from the first look after the plugin starts, so runs from before it are not counted again. Its calls to Dagu are `http_client_request_duration_seconds` with `server_address` Dagu's.

## Pausing

Pause a workflow in Dagu: suspend its DAG in Dagu's UI or API. Dagu keeps that, and kigumi only reads it:

- The Workflow's page and Triggers tab show it as paused in Dagu, with a link to the DAG.
- A paused DAG's schedule starts nothing, and the [workflows](../workflows/README.md) plugin starts nothing from the Workflow's repository triggers either: their decisions say `Paused`.
- When the plugin sees a DAG paused or resumed, it tells the Workflow's team (`trigger-changed`).
- **Status:** `Scheduled` is `False`, `Paused`, severity Info.

kigumi has no pause of its own, so there is nothing to keep in step with Dagu.

## Approvals

A step that needs a person's go-ahead has an approval gate. Dagu runs the step, then holds the run until someone approves or rejects it:

```yaml
steps:
  - id: plan
    run: terraform plan -no-color
    output: PLAN                       # what the approver reviews
    approval:
      prompt: Apply this plan to ${ENVIRONMENT}?
      input: [ticket]                  # values approving asks for
      required: [ticket]
  - id: apply
    depends: [plan]
    run: terraform apply -auto-approve
```

- **Shown where runs are:** the run's `waits` say what it waits for, with the prompt (the run's params filled in), the values to give, and what to review: the step's output variable, up to 64 KiB, for who may read logs.
- **Decided in kigumi:** Approve or Reject on the run calls Dagu's own approve or reject. It needs `workflow.wait.use`, checked again with the run's context. A wait's `canDecide` is that same check, so the page offers Approve only to who would be allowed. Each decision goes to kigumi's audit trail first (`workflow.run.decide`), with who, the step and the reason.
- **Dagu keeps the wait:** a run stopped or deleted in Dagu has nothing to approve, and deciding one that no longer waits answers 409. Dagu's gates don't expire, so neither do they in kigumi.
- **A rejected run** is `cancelled`, with the label `rejected`.
- **Decided, then shown:** the run's `approvals` list each gate decided, as Dagu records it: when, the values given, and the reason for a rejection. Dagu records the decider as this plugin's own account, so who decided is in kigumi's audit trail (`workflow.run.decide`, correlated by the run's id), not on the run.
- **Goes on as a retry:** Dagu resumes an approved run in place as a retry, so its `trigger` becomes `retry`. `startedBy` stays who started it.
- **Told:** when a run starts to wait, the Workflow's teams hear of it (`run-waiting`), once per wait.

**Keep people from approving their own runs.** The check has who started the run as `context.startedBy`, so a policy can refuse it:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: { name: four-eyes }
spec:
  rules:
    - effect: deny
      subjects: ["*"]
      permissions: [workflow.wait.use]
      when: context.?startedBy.orValue("") == user.sub
```

**Make kigumi the only way in.** Anyone who can approve in Dagu itself skips kigumi's permissions and audit trail. In production, give the plugin's Dagu account the operator role, and people only Dagu's viewer role, or no Dagu access at all. Dagu records the plugin's account as the approver; kigumi's audit trail has the person. To have the name in Dagu too, give the gate an `approver` input and fill it in when you approve.

## Skipped runs

A DAG whose precondition is not met, such as [kigumi's run gate](../workflows/README.md#run-gate), does not run, and Dagu calls the run aborted, as it does one someone stopped. The plugin tells them apart from the run's details: a skipped run is `cancelled` with the label `skipped`, its error the precondition's, tells nobody it finished, and is the Workflows' `LastRun` as `Skipped` (Info). The watcher learns it before telling browsers the run changed, and the last 4096 aborted runs are remembered. A list looks up those it has not learnt, such as runs from before the plugin started: at most 20 a list, within 2 seconds; one Dagu cannot tell of in time is listed aborted, and looked up again next time.

## Suspended Workflows

A Workflow's [`spec.suspend`](../workflows/README.md#run-gate) holds back scheduled runs only when they ask kigumi's gate, and Dagu runs a DAG's `preconditions` before any step. The plugin reads them: a schedule's trigger says `gated` when one runs `kigumi workflow gate <namespace>/<name>` naming the Workflow, a DAG run by several Workflows naming each. A Workflow with `spec.suspend` enabled and a schedule has the condition `Suspend`: `True`, `Enforced`, or `False`, `NotGated` (Warning) when its DAG does not ask its gate, so the suspend does nothing.

## Links to runs

After starting, users get a link to the run:

- Started from an entity's Workflows tab: the entity's **Runs** tab, when the run has all of its kind's labels (`kindLabels` for it, else `entityLabels`), the ones its runs are found by.
- Otherwise: the run on the Workflow's catalog page, when the [workflows](../workflows/README.md#runs) plugin shows runs there.
- Otherwise: the run in Dagu.

The workflows plugin shows runs on Workflow pages when its `runs.match` has `workflow` (the default does) and this plugin has labels for the `workflow` kind (`kindLabels.workflow`, and a `match` with `workflow`).

## Notifications

With [notifications](../notifications/README.md) (`notify.v1`) installed, the plugin tells people how runs ended. It asks Dagu every `notify.interval` for runs that finished, and sends one notification per run:

| Topic | Severity | When |
|---|---|---|
| `run-failed` | warning | The run failed, or some of its steps failed |
| `run-recovered` | info | The DAG succeeded after its last run failed |
| `run-succeeded` | info | The run succeeded |
| `run-cancelled` | info | Someone stopped the run, or rejected it at an approval gate |
| `run-waiting` | warning | The run waits at an approval gate; told to the Workflow's teams once per wait, whatever `kigumi/notify-on` says |
| `trigger-changed` | info | The DAG was paused or resumed in Dagu; told to the Workflow's teams, whatever `kigumi/notify-on` says |

**Who hears.** Who started the run in kigumi (its `started-by` [label](#run-labels)), of every outcome, unless `notify.starter` is off; they turn off topics they do not want in their settings. And the teams of the Workflows that run the DAG, for the outcomes they choose:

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

- `kigumi/notify`: groups and users, comma-separated. A bare name is a group in the Workflow's namespace.
- `kigumi/notify-on`: `failed`, `recovered`, `succeeded`, `cancelled`, or `finished` for all. With `succeeded`, recoveries come too.

A run started from one Workflow, with that Workflow's `labels`, tells only its team, even when other Workflows run the same DAG. A run started in Dagu, such as on its schedule, tells the teams of every Workflow that runs the DAG. A run of a DAG no Workflow runs, started outside kigumi, tells nobody.

**What it says.** The Workflow's title and the outcome, such as "Create a service failed"; who started it and how long it took; a link to the run on the Workflow's Runs tab, or else the Workflow's page. Labels to silence on: `workflow`, `dag`, `status`, and the run's own labels, such as `env`.

**Each run once.** The plugin remembers the runs it told of in `watched-runs.json` in its data directory, so a restart neither repeats nor misses one. A run is tried again at the next check while notify.v1 is busy or down; one it refuses for good is logged and passed over. Runs are told in the order they finished, so one tried again holds back those after it. After a restart, the catalog may answer before it has read every source, such as while a git source still clones, and a run's Workflow may be missing: for up to two minutes after the plugin starts, runs wait for the catalog to read them all, rather than being told to the wrong teams or to none. After that, they are told with the Workflows the catalog has, and the plugin logs that the catalog is still incomplete. The catalog's Workflows are read again every minute. On its first start, and while notify.v1 is not installed, runs are passed over as they finish, so installing it later does not tell of old ones. Runs that started more than `notify.lookback` ago are not told of. Without a data directory (`KIGUMI_DATA_DIR`, which core gives every plugin it runs), the plugin tells of no runs.

## Permissions

With [permission-rbac](../permission-rbac/README.md) or another permission plugin installed, each call is checked on the entity:

| Permission | Allows |
|---|---|
| `workflow.run.start` | Starting a run of a Workflow; retry and Run again |
| `workflow.run.read` | Seeing the runs of an entity |
| `workflow.log.read` | Reading a run's logs |
| `workflow.run.stop` | Stop and Cancel |
| `workflow.run.delete` | Delete |
| `workflow.wait.use` | Approving and rejecting a run's approval gate |

The [workflows](../workflows/README.md#only-what-the-user-may-use) plugin declares `workflows.field.use`, which this plugin checks too, for each value of an entity field whose `requires` names it.

A run is seen only through an entity the user can read and holds `workflow.run.read` on, and only if it is one of that entity's runs, found by its labels, or for a Workflow by its DAG (see [Runs](#runs)). Any other run is not found, the same answer as one that does not exist, so a permission on one entity never reaches another's runs. Users see only the actions they may take.

Starting a run needs `workflow.run.start` on the Workflow entity. Approving or rejecting a waiting run needs `workflow.wait.use` on the entity the run is seen through, checked again with the run's context and `context.startedBy` (see [Approvals](#approvals)). A Workflow the user can't read can't be started.

When a run starts, `workflow.run.start` is checked again with the run's labels (the Workflow's `spec.labels`, the configured labels, `started-by` and `kigumi-workflow`) as `context.labels`, `context.target`, the entity the run is for, `context.fields`, its [entity fields](../workflows/README.md#entity-fields), and `context.entities`, every entity it touches, the target and the fields' among them, so a [policy](../permission-rbac/docs/policies.md#conditions-cel) can tell production runs from others, for example to block them during a change freeze. A refused run is never sent to Dagu.

An action on a run is checked again the same way, with the run's labels as Dagu reports them, `context.target`, the entity the run is for (the entity acted on; none for a Workflow's own runs), and `context.entities`, the target among them: a change freeze that blocks `workflow.run.start` on production runs also blocks retrying or re-running one.

`context.trigger` says what starts the run: `manual` when it starts, `retry` or `rerun` for those actions. A run Dagu's schedule starts asks [kigumi's run gate](../workflows/README.md#run-gate) first, which checks the same permission with `schedule`, so one policy holds back both.

Every entity a check gets, the one acted on as the resource and those in the context, is the catalog's entity in full, read by the plugin after the user's own read says they may use it. The user's view leaves out refs to entities they may not read, such as a production service's Environment, and a freeze judged on it would let them through. What they can read gets only their view: the prefill, the labels and the run's params.

**Entity fields.** A field the Workflow's `spec.fields` makes an entity field must be a text param of the DAG (`bad_fields` otherwise). Its refs are read as the user and made full (`environment:kigumi-system/prod`), and the catalog is asked, as that user, whether the field's entity selector selects each one, so `tiers`, `problems`, `me` and `my-groups` work as the form's picker showed them. A field left out takes the DAG's default first, so the run never gets an entity that was not checked; then the DAG's own checks, such as a pattern, apply to the full refs. Every entity field is sent, `""` when empty, so its param appears once in the run's params.

A field with `where` is resolved after the entity fields its `where` takes the value of, with their full refs, and with the run's entity as the target; its selector is the one the form's picker used (`Field.Selector` of `sdk/go/workflowfields`). A value for it while that cannot be filled in is refused as `depends on TEAM, which is empty` or `needs a target`, and one the filled selector does not select as for any entity field. Fields that depend on each other in a circle make the Workflow `bad_fields`. A retry or rerun also reads the params of the other fields a where names, and is refused (409) when it cannot tell them.

A field with `requires` has each of its values checked as the user, all in one call to `permission.v1`, with the entity as the resource and the context `workflow`, the Workflow, `field`, the field's name, and `target`, the entity the run is for, each in full. A value they may not use is refused (`422`, `invalid_values`) as `you may not use <ref> for this field`, without a reason, and the check is made again when a run is retried or run again (409 `fields_unresolved`, with the field's problem). If `permission.v1` cannot answer, the run is refused (503 `permission_unavailable`), never sent to Dagu.

Retrying or running again a run this plugin started (its `kigumi-workflow` label) reads its entity fields again, from the Workflow and the run's params, as the user, into `context.fields` and `context.entities`, as when it started. It is refused when that cannot be done: a Workflow the user may not read (403), or a field's value that cannot be told from Dagu's params, or entities that no longer resolve, or no longer are ones the field's selector selects for the user (409, `fields_unresolved`). Dagu reports a run's params as one line of `NAME=value` pairs, values unquoted, so a field's param is believed only when its name starts a pair exactly once. Stopping, cancelling and deleting do not need them. A run started in Dagu itself, such as on its schedule, has no such label and no entity fields.

A run started for an entity must be for one the user can read; otherwise it is refused (`bad_entity`). The Workflow's `spec.prefill` is enforced here too, not only locked in the form: a prefilled field the entity has a value for takes that value when left out and is refused when given another, so a caller cannot start a run for a dev entity with production values. A field the entity has no value for, or whose template does not parse, stays free.

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: workflow-operator}
spec:
  permissions: ["workflow.*.read", workflow.run.start, workflow.run.stop]
```

### An entity the rule does not fit

One rule per kind finds every entity's runs. For an entity it does not fit, such as one whose service is named differently in Dagu, the entity says its own value with the annotation `kigumi/labels.<plugin name>` (`labelsAnnotation`), comma-separated `key=value` pairs:

```yaml
kind: Instance
metadata:
  name: receipts-prod
  annotations:
    kigumi/labels.workflow-dagu: service=legacy-receipts
```

It replaces only the keys it names, which must be labels its kind's runs are found by; it is what finds its runs, what a run started for it gets, and so what deployment-source-workflows sees. One key per plugin, whatever the feature. A pair that is not one, a key its kind's rule has not, or a value Dagu does not take is an error: its runs cannot be listed and none starts for it until it is fixed, and [Checks](#checks) says so where it is checked in.

### Scheduled runs

A run Dagu's schedule starts gets only the DAG's own `labels`. For a Workflow that names the entities it is for (`spec.targets` with `names`), the plugin compares them with the labels those entities' runs are found by, and says on the Workflow's page (`Labeled`) when the DAG lacks one: its scheduled runs would show on no page of theirs and count as no deployment of theirs. Targets by kind, type or pattern are not compared: a schedule carries one entity's labels, and the message, which anyone who reads the Workflow sees, names only what its spec does.

## Checks

The plugin provides [`entity-validator.v1`](../../kigumi/spec/capabilities/entity-validator.v1/openapi.yml) for the Workflows whose `spec.engine` is it, with what only the engine can tell: what it refuses when it shows or starts one, and the form fields a Workflow names that the DAG has no param for. It reads each DAG from Dagu, once a check, and checks with the code it starts runs with, so a problem is exactly what a run would do otherwise. The [workflows](../workflows/README.md#checks) plugin checks the rest.

| Problem | Severity |
|---|---|
| `spec.workflow` that is not a DAG name, or a DAG Dagu does not have | error; a missing DAG is a warning in a check, where it may come with the change |
| `spec.labels` that a run cannot have: a key Dagu does not take, one the plugin sets, a template that does not parse | error, as every run of it fails |
| An entity field the DAG has no text param for (`spec.fields.<NAME>`) | error |
| An entity field's `where` that takes `{values.X}` of a field the DAG has no param for (`spec.fields.<NAME>.where`), so the field waits for it and takes nothing | error |
| A label that takes `{values.X}` of a field the DAG has no param for (`spec.labels.<KEY>`), which no run then has | warning |
| A label that reads `{entities.X...}` of a field that is not an entity field taking one entity and not discovering (`spec.labels.<KEY>`), which no run then has | warning |
| A label that takes a field holding an entity ref with no pipe that takes a part of it, such as `{spec.owner}` for `{spec.owner\|name}` (`spec.labels.<KEY>`), which Dagu refuses, so no run starts | error |
| A `spec.prefill` field, or one in `spec.steps`, that the DAG has no param for, which is left out | warning |
| Dagu that cannot be asked: the params are not checked | warning |
| On an entity of a kind whose runs are shown (`match`), a labels annotation (`metadata.annotations.kigumi/labels.<plugin>`) that is not `key=value` pairs, names a key its kind's runs are not found by, or a value Dagu does not take | error in a check; a warning when the catalog loads, so the entity stays |

## Configuration

| Key | Default | Description |
|---|---|---|
| `url` | required | Dagu's base URL |
| `tokenFile` | none | File with a Dagu API key. It starts runs, reads them and acts on them, so it needs the `operator` role, and `developer` to delete a run. Read on every call, so it can be rotated in place |
| `labels` | none | Labels added to every run (1 to 10) |
| `entityLabels` | none | The labels another entity's runs are found by, templates of its fields. A run started for an entity with all of them is linked there |
| `kindLabels` | none | Other labels for one kind, in place of `entityLabels`. Not `workflow`: a Workflow's runs are its DAG's |
| `labelsAnnotation` | `kigumi/labels.<plugin name>` | The annotation by which an entity the rule for its kind does not fit gives its own label values; see [An entity the rule does not fit](#an-entity-the-rule-does-not-fit) |
| `match` | `{kinds: [component]}` | The entities whose runs are shown, as an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"): `kinds`, `types`, `lifecycles`, `tiers`, `namespaces`, `names`, `tags`, `labels`, `annotations`, `owners`, `systems`, `environments`, `within`, `relations`, `fields`, `problems` and `not` |
| `match.within`, `match.tiers`, `match.problems` | | What only the catalog knows of an entity: what it is inside, at any depth, its tier and its problems. The catalog is asked, as the plugin and for no user, so `match` selects the same entities whoever looks, as the catalog's Runs tab does; while the catalog cannot answer, such a match selects nothing |
| `match.owners` with `me` or `my-groups`, `match.groupDepth` | | Select nothing here: runs are listed without a user to ask for |
| `match.filter` | | CEL, not supported by this plugin: a match that sets it is refused |
| `externalUrl` | `url` | Dagu's address for users, when it differs from `url` |
| `refresh` | `15s` | How often a caller may poll again for runs. `0s` leaves the hint out |
| `runningRefresh` | `5s` | Same, while a run is queued, waiting or running. `0s` leaves the hint out |
| `notify` | | [Notifications](#notifications) of finished runs |
| `notify.interval` | `30s` | How often Dagu is asked for runs that finished, `5s` to `10m` |
| `notify.lookback` | `24h` | Runs that started longer ago are not told of, `1h` to `168h` |
| `notify.starter` | `true` | Tell who started a run in kigumi how it ended |

## Development

```sh
make build
make test
```

Dagu is GPL-3.0. This plugin only calls its HTTP API.
