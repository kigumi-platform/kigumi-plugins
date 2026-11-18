# workflow-dagu

Runs kigumi workflows on [Dagu](https://github.com/dagucloud/dagu). People start them from the [workflows](../workflows/README.md) plugin; this plugin turns a Dagu DAG into a form and starts the run.

## Features

- **Forms from DAG params:** types, titles, descriptions, choices, defaults and limits become form fields.
- **Validation before start:** values are checked before Dagu gets them, and Dagu checks them again.
- **Labels on every run,** from the workflow and from admin config, so [catalog-dagu](../catalog-dagu/README.md) shows each run on the right entity.
- **Permission checked** on every start.
- **Engine named:** the workflow's page says it runs on Dagu, linked to the DAG in Dagu (`externalUrl`). Running two, such as prod and staging, give each a `title` in `kigumi.yml`, such as `Dagu (prod)`, and that is the name shown.
- **Schedule shown, paused and resumed:** a DAG's `schedule` is the workflow's trigger, with its crons, zone, whether it is suspended and its next runs as Dagu works them out. One-off and calendar entries are told in words. Who may pauses and resumes it from the workflow's page, which suspends the DAG in Dagu, as Dagu's own suspend does; the DAG file keeps the schedule. Change the schedule itself in the DAG file.
- **Notifications of finished runs** to who started them and the Workflow's team, through [notifications](../notifications/README.md).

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

A run gets the workflow's `spec.labels`, then the labels from config. Config wins on the same key, so admins have the final say. `started-by` is always set to who started it, and `kigumi-workflow` to the Workflow, as `namespace/name`; neither can be configured.

```yaml
kind: Workflow
spec:
  labels:
    service: "{values.SERVICE}"
    env: prod
```

Label values are [templates](../guides/expressions.md#templates) of the Workflow entity's fields, and here may also name `{values.<field>}`, what the form gave a field. Dagu lowercases label values, so the plugin does too. A label whose value is missing is left out.

## Run params

A DAG can be told about its run by declaring params with these names. The plugin fills them when it starts the run, whatever the form sent, and leaves them out of the form:

| Param | Value |
|---|---|
| `KIGUMI_STARTED_BY` | The user who started the run, such as `user:default/alice` |
| `KIGUMI_WORKFLOW` | The Workflow entity, such as `workflow:default/new-service` |
| `KIGUMI_ENTITY` | The entity the run was started from, such as `component:default/payments`; `""` when none |
| `KIGUMI_VALUES` | Every field's value as one JSON object, with the form's types and the defaults of fields left empty, such as `{"NAME":"payments","REPLICAS":2,"PUBLIC":false}` |

Declare them as strings with `default: ""` and not `required`; a DAG that declares none is sent none (Dagu refuses params a DAG does not declare). Dagu's own `DAG_RUN_ID` names the run.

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

## Links to runs

After starting, users get a link to the run:

- Started from an entity's Workflows tab: the entity's **Runs** tab, when the run has all of `entityLabels`.
- Otherwise: the run on the Workflow's catalog page, when catalog-dagu shows runs there.
- Otherwise: the run in Dagu.

To show runs on Workflow pages, give catalog-dagu the same labels for the `workflow` kind:

```yaml
# catalog-dagu config
match: {kinds: [component, workflow]}
kindLabels:
  workflow:
    workflow: "{name}"
```

## Notifications

With [notifications](../notifications/README.md) (`notify.v1`) installed, the plugin tells people how runs ended. It asks Dagu every `notify.interval` for runs that finished, and sends one notification per run:

| Topic | Severity | When |
|---|---|---|
| `run-failed` | warning | The run failed, some of its steps failed, or Dagu rejected it |
| `run-recovered` | info | The DAG succeeded after its last run failed |
| `run-succeeded` | info | The run succeeded |
| `run-cancelled` | info | Someone stopped the run |
| `trigger-changed` | info | Someone paused or resumed the DAG's schedule in kigumi; told to the Workflow's teams, whatever `kigumi/notify-on` says |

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

With [permission-rbac](../permission-rbac/README.md) or another permission plugin installed, starting a run needs `workflow.run.start` on the Workflow entity, and pausing or resuming its schedule `workflow.trigger.manage`. Each pause and resume is logged with who did it, and the Workflow's team is told. A Workflow the user can't read can't be started or paused.

When a run starts, `workflow.run.start` is checked again with the run's labels (the Workflow's `spec.labels`, the configured labels, `started-by` and `kigumi-workflow`) as `context.labels`, `context.target`, the entity the run is for, `context.fields`, its [entity fields](../workflows/README.md#entity-fields), and `context.entities`, every entity it touches, the target and the fields' among them, so a [policy](../permission-rbac/docs/policies.md#conditions-cel) can tell production runs from others, for example to block them during a change freeze. A refused run is never sent to Dagu.

Every entity a check gets, the Workflow as the resource and those in the context, is the catalog's entity in full, read by the plugin after the user's own read says they may use it. The user's view leaves out refs to entities they may not read, such as a production service's Environment, and a freeze judged on it would let them through. What they can read gets only their view: the prefill, the labels and the run's params.

**Entity fields.** A field the Workflow's `spec.fields` makes an entity field must be a text param of the DAG (`bad_fields` otherwise). Its refs are read as the user and made full (`environment:kigumi-system/prod`), and a field left out takes the DAG's default first, so the run never gets an entity that was not checked; then the DAG's own checks, such as a pattern, apply to the full refs. Every entity field is sent, `""` when empty, so its param appears once in the run's params, which [catalog-dagu](../catalog-dagu/README.md#permissions) reads back to check a retry or rerun the same way.

A run started for an entity must be for one the user can read; otherwise it is refused (`bad_entity`). The Workflow's `spec.prefill` is enforced here too, not only locked in the form: a prefilled field the entity has a value for takes that value when left out and is refused when given another, so a caller cannot start a run for a dev entity with production values. A field the entity has no value for, or whose template does not parse, stays free.

## Configuration

| Key | Default | Description |
|---|---|---|
| `url` | required | Dagu's base URL |
| `tokenFile` | none | File with a Dagu API key (`operator` role). Read on every call, so it can be rotated in place |
| `labels` | none | Labels added to every run (1 to 10). Use the ones catalog-dagu uses for the `workflow` kind |
| `entityLabels` | none | The labels catalog-dagu finds an entity's runs by. Needed for links to an entity's Runs tab |
| `externalUrl` | `url` | Dagu's address for users, when it differs from `url` |
| `notify` | | [Notifications](#notifications) of finished runs |
| `notify.interval` | `30s` | How often Dagu is asked for runs that finished, `5s` to `10m` |
| `notify.lookback` | `24h` | Runs that started longer ago are not told of, `1h` to `168h` |
| `notify.starter` | `true` | Tell who started a run in kigumi how it ended |

Dagu's community edition allows two API keys, so this one may have to be shared with catalog-dagu's `actionsTokenFile`.

## Development

```sh
make build
make test
```

Dagu is GPL-3.0. This plugin only calls its HTTP API.
