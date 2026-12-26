# Writing DAGs

For people who write the Dagu DAGs behind kigumi Workflows. The [quick start](../README.md#quick-start) shows how a DAG's params become a form.

| You want to | Read |
|---|---|
| Tell the DAG who started it, and for what | [Run params](#run-params) |
| Read a secret in a step | [Secrets](#secrets) |
| Create files from templates | [Templates](#templates) |
| Have someone approve a step | [Ask for an approval](#ask-for-an-approval) |
| Let kigumi hold back scheduled runs | [Ask the run gate](#ask-the-run-gate) |
| Label runs | [Run labels](#run-labels) |
| Use entity and picker fields | [Fields from the Workflow](#fields-from-the-workflow) |

## Run params

Declare a param with one of these names, and the plugin fills it in. It never shows in the form, and a value sent for it is replaced.

| Param | Value |
|---|---|
| `KIGUMI_STARTED_BY` | Who started the run, such as `user:default/alice` |
| `KIGUMI_WORKFLOW` | The Workflow, such as `workflow:default/new-service` |
| `KIGUMI_ENTITY` | The entity it was started from, such as `component:default/payments`. Else empty. |
| `KIGUMI_VALUES` | [The whole form as JSON](#the-form-as-json) |
| `KIGUMI_TRIGGER` | [What started it](#what-a-trigger-sends), for a run that a trigger started |
| `KIGUMI_SECRETS` | [Where the Workflow's secrets are kept](#secrets), never their values |
| `TRACEPARENT` | [The trace](#traces) of the request that started it |

Declare each as an optional string:

```yaml
params:
  - name: KIGUMI_STARTED_BY
    type: string
    default: ""
```

Don't make them `required`. The plugin sends only the ones a DAG declares, as Dagu refuses others. Dagu's own `DAG_RUN_ID` has the run's id.

### The form as JSON

`KIGUMI_VALUES` has every field, with the form's types and the defaults of fields left empty:

```json
{"NAME": "payments", "REPLICAS": 2, "PUBLIC": false}
```

### What a trigger sends

`KIGUMI_TRIGGER` describes the change, for a run that a [trigger](../../workflows/docs/triggers.md) started. For a push:

```json
{"trigger": "build-on-main", "ref": "refs/heads/main", "after": "9f1c…"}
```

It also has the files that matched, and the pull request if there is one. For a tool's event it has the [event's fields](../../workflows/docs/triggers.md#what-a-run-is-told). For any other run it is `{}`.

Only the trigger's service account can start such a run. The run's trigger is `repository`, and it has the label `kigumi-trigger`.

### Traces

`TRACEPARENT` is the [W3C](https://www.w3.org/TR/trace-context/) trace of the request that started the run. Tools that use OpenTelemetry read it by themselves, so a step's spans join kigumi's trace. It is empty when there is no trace, and for runs that Dagu starts, such as on a schedule.

A DAG with Dagu's own tracing (`otel:`) gives its steps Dagu's trace instead. Look at both in your collector: whether Dagu continues kigumi's trace is up to Dagu.

## Secrets

Name the secrets a run needs in the Workflow. Each is in a `SecretStore` that the Workflow's owner owns or shares:

```yaml
kind: Workflow
spec:
  secrets:
    gitToken: {store: payments-prod, key: github, property: token}
```

The run is told where each one is, as JSON. kigumi never has the value:

```json
{"gitToken": {"type": "vault", "address": "https://vault.example.com", "mount": "secret", "path": "teams/payments/prod/github", "property": "token"}}
```

The step then reads the secret itself, with its team's own sign-in to Vault.

**For runs that people and triggers start,** declare the param `KIGUMI_SECRETS`:

```yaml
params:
  - name: KIGUMI_SECRETS
    type: string
    default: ""
steps:
  - name: push
    script: |
      where() { printf '%s' "$KIGUMI_SECRETS" | jq -r ".gitToken.$1"; }
      GIT_TOKEN=$(vault kv get -mount="$(where mount)" -field="$(where property)" "$(where path)")
      export GIT_TOKEN
      ./push.sh
```

**For a DAG with a schedule,** have the [run gate](#ask-the-run-gate) write them to a file. That works for all its runs:

```yaml
schedule: "0 2 * * *"
preconditions:
  - condition: kigumi workflow gate default/receipts-backup --run "$DAG_NAME~$DAG_RUN_ID" --on-error deny --secrets-file secrets.json
steps:
  - name: backup
    script: |
      where() { jq -r ".gitToken.$1" "$DAG_RUN_WORK_DIR/secrets.json"; }
```

Dagu runs the gate in the run's own work directory, so each run has its own file.

- **A run that needs its secrets doesn't start without them.** When the owner can't use a store, or the `secrets` plugin is down, the start is refused and says why.
- **A secret that isn't in its store yet** doesn't stop the run. The step fails when it reads it.
- **When a secret has moved,** an old run can't be retried or run again. Start a new one. The same goes for a run that was itself run again, as Dagu doesn't keep which workflow it is from.
- **Keep the value in the step.** Don't print it, and don't give the step an `output` that holds it: Dagu keeps both.
- **A run's page doesn't show `KIGUMI_SECRETS`.** Dagu's own page does.

## Templates

kigumi has no template format. A step runs the tool your team uses, such as [gomplate](https://docs.gomplate.ca), cookiecutter, copier or Helm. It then puts the result where it belongs: a new repository, a pull request or a directory.

Each field is an environment variable of its name. To pass every field at once, use `KIGUMI_VALUES`. A field added to the form then reaches the template without a change to the DAG. With gomplate:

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

With cookiecutter, pass the fields it needs: `cookiecutter --no-input templates/service name="$NAME"`.

- **Into the catalog:** put the `catalog-info.yaml` where a catalog source reads. The entity appears once the source has read it.
- **Check it first** with a step that runs `kigumi catalog validate`. A broken template then fails the run, not the catalog.

The [demo](../../examples/demo/README.md)'s `create-service` works this way, with `examples/demo/templates/service`.

### Say who created it

The two annotations above show on the entity's page as **Created by** and **Created with**. They link to the catalog when it has them.

They are for people to read: anyone who can edit the file can change them. The run in Dagu, with its `started-by` label, is the record. Who looks after the entity is its `spec.owner`.

## Ask for an approval

Give a step an `approval`. Dagu runs the step, then holds the run until someone approves or rejects it:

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

- **What people see:** the prompt with the run's params filled in, the values to give, and the step's output, up to 64 KiB. Seeing the output needs `workflow.log.read`.
- **Who decides:** people with `workflow.wait.use`, in kigumi. You can [keep people from approving their own runs](permissions.md#approvals).
- **The team is told** when a run starts to wait, once for each wait.
- **After approval** the run goes on as a retry, so its trigger becomes `retry`. Who started it stays.
- **A rejected run** is `cancelled`, with the label `rejected`.
- **It never expires.** Dagu keeps the wait. A run that is stopped or deleted there has nothing left to approve, and a late decision gets a 409.

Dagu records this plugin's account as the approver. kigumi's audit trail has the person (`workflow.run.decide`, with the step, the reason and the run's id). To have the name in Dagu too, add an `approver` input and fill it in.

## Ask the run gate

The [run gate](../../workflows/docs/run-gate.md) lets kigumi hold back runs that Dagu starts. Make it the DAG's first precondition:

```yaml
schedule: "*/5 * * * *"
preconditions:
  - condition: kigumi workflow gate default/receipts-backup --run "$DAG_NAME~$DAG_RUN_ID" --on-error allow
```

Dagu checks preconditions before any step. When the gate says no, the run is [skipped](runs.md#skipped-runs). Name the Workflow in full, `<namespace>/<name>`. A DAG that several Workflows use needs one precondition for each.

## Run labels

Add labels to a run with the Workflow's `spec.labels`:

```yaml
kind: Workflow
spec:
  labels:
    service: "{values.SERVICE}"
    system: "{entities.SERVICE.spec.system|name}"
    env: prod
```

A value is a [template](../../guides/expressions.md#templates):

| In a value | Is |
|---|---|
| `{name}` | A field of the Workflow |
| `{values.SERVICE}` | What the form has in a field |
| `{entities.SERVICE.spec.system}` | A field of the entity picked there, as the person starting the run sees it |

Dagu has rules for label values:

- **Lowercase.** The plugin turns values into lowercase, as Dagu does.
- **No `:`,** which every entity ref has. Take a part of the ref with a pipe, such as `|name`. A Workflow without one is an error, and in the plugin's config it stops the start.
- **A label with no value is left out.**

### Where labels come from

When two give the same key, the later one wins:

1. The [labels the entity's runs are found by](runs.md#which-runs-an-entity-has). For an instance, those of what it is an instance of (`spec.instanceOf`) come first, then its own. The run then shows on both pages.
2. The Workflow's `spec.labels`.
3. `labels` in the plugin's config, so the operator has the final say.

The plugin always sets these itself:

| Label | Value |
|---|---|
| `started-by` | Who started the run |
| `kigumi-workflow` | The Workflow, as `namespace/name` |
| `kigumi-entity` | The entity it was started for |
| `kigumi-trigger` | The trigger that started it, if any |

## Fields from the Workflow

A Workflow can make a param an [entity field](../../workflows/docs/forms.md#pick-entities) or a [picker field](../../workflows/docs/forms.md#pick-something-else). For both:

- The DAG's param must be text.
- Every field that another one uses, in `where` or `depends`, must be a param of the DAG.
- A field left out takes the DAG's default, which is then checked like any value.
- The DAG's own checks, such as a pattern, apply to what the run gets. For entities, that is full refs such as `environment:kigumi-system/prod`.

The plugin checks the values as the person who starts the run, and again for a retry. A value it can't check is never sent to Dagu.

**A picker value can't have a space.** Dagu gives params back without quotes, so a retry couldn't read it again.
