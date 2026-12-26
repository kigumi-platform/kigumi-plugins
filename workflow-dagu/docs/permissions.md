# Permissions in detail

For people who write policies. The [README](../README.md#permissions) lists the permissions.

## What each action needs

| Action | Permission | On |
|---|---|---|
| Start | `workflow.run.start` | The Workflow, which the user must be able to read |
| See runs | `workflow.run.read` | The entity whose page they are on |
| Stop, cancel, retry, run again, delete | The action's own | The same entity |
| Approve, reject | `workflow.wait.use` | The same entity |

A run belongs to an entity by [its labels](runs.md#which-runs-an-entity-has), or to a Workflow by its DAG. Through any other entity it is not found. A permission on one entity never reaches another entity's runs.

## What a policy can use

When a run starts, and for each action on one, the policy also gets details of the run:

| Name | Has |
|---|---|
| `context.labels` | The run's labels |
| `context.target` | The entity the run is for. None for a Workflow's own runs. |
| `context.fields` | The entities picked in the form, by field |
| `context.entities` | All of these entities together |
| `context.trigger` | For a start `manual`, or `repository` when a [trigger](../../workflows/docs/triggers.md) starts it. `retry` or `rerun` for those actions. |

With these, a policy can deny every run that touches production during a change freeze, also a retry of an old one. See [policies](../../permission-rbac/docs/policies.md#conditions-cel) for the full example.

A run that Dagu's schedule starts isn't checked by itself. With [the run gate](writing-dags.md#ask-the-run-gate), it is checked for the same permission, with the trigger `schedule`. One policy then holds back both.

**Policies see entities in full,** not as the user sees them. A user's view can lack a production service's Environment, and a freeze that relied on it would let the run through. The user still gets only their own view, in filled-in fields, labels and params.

## Approvals

The check for `workflow.wait.use` also has who started the run. This keeps people from approving their own runs:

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

`context.startedBy` is empty for a run that Dagu started. `context.decision` is `approve` or `reject`. The page offers Approve only to people this check allows.

**Make kigumi the only way in.** Whoever can approve in Dagu itself skips this check and the audit trail. In production, give the plugin's Dagu account the operator role. Give people only the viewer role, or no access to Dagu.

## Values the user picks

- **The entity a run is for** must be one the user can read. Otherwise the answer is `bad_entity`.
- **Filled-in fields** (`spec.prefill`) are enforced. A caller can't start a run for a development entity with production values.
- **Entity fields** are checked as the user. A value must be readable and match the field's selector.
- **A field with `requires`** needs the user to hold that permission, such as `workflows.field.use`, on each entity they pick. The refusal names the entity and gives no reason.

[Forms](../../workflows/docs/forms.md) has how to write these.

## Retry and Run again

The same checks are made again, as the user who asks. The plugin reads the values back from the run in Dagu. It refuses the action when it can't be sure:

| Answer | Why |
|---|---|
| 403 | The user may not read the Workflow, or may not start it |
| 409 `fields_unresolved` | A value can't be read back, or isn't one the user may pick any more |

Dagu gives params as one line without quotes. A field counts only when its name starts exactly one of the pairs. Stop, cancel and delete don't need the fields. A run started in Dagu itself has none.

## When something can't be checked

A run is never sent to Dagu unchecked.

| Answer | Why |
|---|---|
| 422 `invalid_values` | A value isn't one the user may give. The answer names the field. |
| 422 `bad_fields` | The Workflow's fields don't fit the DAG, such as an entity field that isn't text |
| 503 `upstream_error` | The catalog or a picker doesn't answer, or the picker can't name values |
| 503 `permission_unavailable` | Permissions can't be checked |
