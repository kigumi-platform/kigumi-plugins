# Checks

The plugin checks each Workflow it runs, with what only Dagu can tell. A problem shows on the Workflow's catalog page and in `kigumi catalog validate --server`. The [workflows plugin](../../workflows/docs/checks.md) checks the rest.

The checks use the code that starts runs. A problem shown here is what a run would meet.

| Field | Problem | Severity |
|---|---|---|
| `spec.workflow` | It isn't a DAG name. | error |
| `spec.workflow` | Dagu has no such DAG. | error; a warning in `validate`, as the DAG may come with the change |
| `spec.fields.<NAME>` | The DAG has no text param for it. | error |
| `spec.fields.<NAME>.where` | It uses `{values.X}`, and the DAG has no param `X`. The field then takes nothing. | error |
| `spec.labels.<KEY>` | Dagu doesn't take the key, the plugin sets it itself, or the template doesn't parse. No run starts. | error |
| `spec.labels.<KEY>` | It holds an entity ref without a pipe, such as `{spec.owner}` for `{spec.owner\|name}`. No run starts. | error |
| `spec.labels.<KEY>` | It uses `{values.X}`, and the DAG has no param `X`. No run has the label. | warning |
| `spec.labels.<KEY>` | It uses `{entities.X...}`, and `X` isn't an entity field, takes several, or has `discover`. No run has the label. | warning |
| `spec.secrets` | The DAG has no param `KIGUMI_SECRETS`, or its schedule starts runs without `--secrets-file` in the [run gate](writing-dags.md#secrets). Those runs aren't told where the secrets are. | warning |
| `spec.prefill`, `spec.steps` | They name a field the DAG has no param for. It is left out. | warning |

When Dagu can't be asked, the params aren't checked. That is a warning too.

**On other entities** that show runs (`match`), the plugin checks the annotation for [an entity the rule does not fit](runs.md#an-entity-the-rule-does-not-fit). It must be `key=value` pairs, with keys that find the kind's runs and values Dagu takes. A mistake is an error in `validate`. When the catalog loads it, it is a warning, so the entity stays.
