# The run gate

An engine starts scheduled runs by itself, without asking kigumi. With the gate, each run first asks kigumi whether to go on. A run that may not is skipped. You can then:

- suspend a Workflow's schedule for a while, in git
- hold back every scheduled run during a change freeze, with one policy

The gate is a step in the engine's own workflow:

```sh
kigumi workflow gate default/receipts-backup --run "$RUN_ID" --on-error deny
```

**It holds back only runs that ask.** kigumi doesn't change the engine's settings. To make sure every workflow asks, check it where workflows are deployed. For Argo's CronWorkflows that can be a Kubernetes admission policy, such as Kyverno or ValidatingAdmissionPolicy.

## Which way to stop runs

| You want to | Do this |
|---|---|
| Stop a schedule now, as in an incident | Pause it in the engine. The Workflow's own [triggers](triggers.md) stop too. |
| Stop a schedule for a while, with a review | [`spec.suspend`](#suspend-a-schedule) in the Workflow, in git |
| Hold back runs everywhere, such as a change freeze | [A policy](#hold-runs-back-with-a-policy) on `workflow.run.start` |

## Set it up

**1. Make a service account** for the gate, with a [token](../../auth-token/README.md), and grant it only what it needs:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: workflow-gate}
spec:
  rules:
    - effect: allow
      subjects: [serviceaccount:default/workflow-gate]
      permissions: [catalog.entity.read, workflows.gate.use, workflow.run.read]
      resources: {types: [catalog-entity], kinds: [workflow]}
    - effect: allow            # it starts only what its schedule starts
      subjects: [serviceaccount:default/workflow-gate]
      permissions: [workflow.run.start]
      resources: {types: [catalog-entity], kinds: [workflow]}
      when: context.?trigger.orValue("") == "schedule"
```

**2. Run the command first** in the engine's workflow, such as in a precondition. The engine's README shows how, and where the run's id comes from: see [workflow-dagu](../../workflow-dagu/docs/writing-dags.md#ask-the-run-gate).

**3. Give the step its settings:**

| Variable | Value |
|---|---|
| `KIGUMI_SERVER` | kigumi's URL |
| `KIGUMI_API_TOKEN` | The account's token |
| `KIGUMI_API_TOKEN_FILE` | Or a file that holds it, such as a mounted secret |

The command ends with one of these codes:

| Exit code | Meaning |
|---|---|
| 0 | Go on |
| 3 | Skip the run |
| 1 | kigumi couldn't answer, with `--on-error deny` |

`--on-error` has no default: you choose which way your runs fail. With `allow`, the run goes on when kigumi can't answer. The command tries three times, 5 seconds each.

## Tell a run where its secrets are

A Workflow names the secrets its runs need in `spec.secrets`. A run started in kigumi is told where they are by its engine. A run that the engine starts by itself can ask the gate:

```sh
kigumi workflow gate default/receipts-backup --run "$RUN_ID" --on-error deny --secrets-file secrets.json
```

The file has each secret's location by name, never its value. The run's steps read the secrets with their own access.

With `--secrets-file`, a run that can't be told ends with code 1, whatever `--on-error` says. When the Workflow's owner can't use one of the secrets, the run is skipped, and the answer says why.

## Suspend a schedule

```yaml
spec:
  suspend:
    enabled: true
    reason: Paused for the payments migration, INC-1234
    until: "2026-12-01T09:00:00+09:00"
```

The gate then skips the runs that the schedule starts. People can still start the Workflow, as with a Kubernetes CronJob's suspend. The Workflow's own triggers start nothing either.

After `until`, the runs go on again. The Workflow's page shows the suspend while it holds, and marks the next runs that will be skipped. Once `until` has passed, it asks you to remove the suspend.

Some engines can tell whether their workflow asks the gate. When it doesn't, the page warns that the suspend has no effect.

## Hold runs back with a policy

The gate asks for `workflow.run.start`, the permission the engine checks when a person starts a run. One policy then holds back both. For a change freeze, use a deny with [`activeDuring`](../../permission-rbac/docs/policies.md) a Schedule.

A deny for `subjects: ["*"]` matches service accounts too, so the gate's account needs no rule of its own.

A run started in the engine itself, outside kigumi, asks with the trigger `manual`. The policy above denies that. Start it in kigumi, as yourself.

## See what the gate answered

The last answer is the Workflow's `Admitted` condition on its catalog page:

> Run receipts-backup~0352…, by schedule, was skipped at 2026-12-28 02:00 UTC: workflow.run.start is denied by policy/change-freeze#0

It is kept in memory, so after a restart it shows with the next answer. Every answer is also in the plugin's log, as `workflow run gate`.

## How it decides

The command calls `GET /api/workflows/workflows/<namespace>/<name>/gate`. The answer is `{allowed, reason, message, trigger, rule?, until?, secrets?}`. In order, the gate:

1. **Reads the Workflow** as the caller, who needs `workflows.gate.use` on it. Without it the answer is 403.
2. **Finds what started the run.** With `run`, the id [`workflow.v1`](../../../kigumi/spec/capabilities/workflow.v1/openapi.yml) gives the run, it asks the engine, as the caller (`workflow.run.read`). A run started in kigumi was checked then, and goes on: `StartedInKigumi`.
3. **Looks at `spec.suspend`,** for a run its schedule started. While it holds, the answer is `Suspended`.
4. **Asks for `workflow.run.start`** as the caller. The answer is `Allowed` or `Denied`, with the rule that decided, such as `policy/change-freeze#0`.
5. **Finds the secrets,** when `secrets=true` asks for them. The answer then has `secrets`, or is `SecretsUnusable`.

The policy sees `context.trigger`, `context.labels` and `context.entities`. A person's start has the trigger `manual`, `retry` or `rerun`.

**An engine that can't show its runs** can describe one instead of sending `run`:

| Parameter | Value |
|---|---|
| `trigger` | `schedule`, `api`, `manual`, `retry`, `rerun`, `repository` or `other` |
| `label` | `key=value`, up to 50 |

Send `run` or `trigger`, not both. `label` goes only with `trigger`. With either, `entity` can name up to 20 entities by full ref, which the caller must be able to read.

When permissions can't be checked, or nobody can say where the secrets are, the answer is 503. When the catalog or the engine doesn't answer, it is 502. `--on-error` decides then.
