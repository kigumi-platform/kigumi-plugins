# deployment-source-workflows

Shows workflow runs as deployments. Point a catalog Workflow at the form fields with the version and the environment, and its runs show on the [Deployments](../deployments/README.md) tab.

It works with every workflow engine, such as [workflow-dagu](../workflow-dagu/README.md). Install it once. Deploy tools that aren't workflow engines need a plugin of their own. For Argo CD, that is [deployment-source-argocd](../deployment-source-argocd/README.md).

## Quick start

```yaml
plugins:
  - name: deployment-source-workflows
    run: ./kigumi-plugins/deployment-source-workflows/bin/deployment-source-workflows
    serviceAccount: deployment-source-workflows
```

Then say which Workflow deploys:

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: deploy-service
spec:
  engine: workflow-dagu
  workflow: deploy-service
  targets:
    - kinds: [component]
  deployment:
    version: VERSION         # the form field with the version
    revision: GIT_SHA        # optional: the commit
    image: IMAGE             # optional: the image, such as ghcr.io/acme/receipts:1.4.2
    environment: ENVIRONMENT # optional: the field with the Environment
```

Grant the plugin what it reads, and people the deployments: see [Permissions](#permissions).

## Whose deployment a run is

1. The entity the run was started for. For a run the engine started itself, the entity whose labels it has.
2. If the Workflow names an `environment` field, and that entity has an instance in the run's Environment, it is the instance's deployment.

The Workflow's `targets` must select the entity. Otherwise the run is nobody's deployment, so a run can't pass as another service's deploy.

| A run that | Shows as |
|---|---|
| Has no version | Version `unknown` |
| Is queued, waiting or running | In progress |
| Was skipped | Nothing |

## Permissions

**People** see an entity's deployments when they can read the entity and hold `deployment-source.history.read` on it. They need no access to the runs' logs or other parameters.

**The plugin** reads the engines as itself, not as the person. It needs these on the entities whose deployments show:

- `workflow.run.read`
- `catalog.entity.read`

`serviceAccount` in the quick start names the account that holds them, a ServiceAccount in the catalog that your team owns. Without `serviceAccount`, grant the plugin itself: `plugins: [deployment-source-workflows]` in a RoleBinding.

| If the plugin | You see |
|---|---|
| May not read an entity | `503 plugin_not_granted` |
| Is refused by an engine | A warning on the tab |

## How fresh it is

A new deployment shows in about a second. The plugin keeps an answer for everyone who may see it, and drops it when a run, entity or Workflow behind it changes. Open Deployments tabs then update.

`cacheTTL` limits how long an answer is kept, in case a change was missed. While the plugin can't hear changes, such as while core restarts, it keeps none longer than 15 seconds. Its condition `Watching` on the Status page then shows that. The same 15 seconds hold for an answer made while the catalog was still loading. An answer with warnings is never kept.

## Configuration

| Key | Default | Description |
|---|---|---|
| `cacheTTL` | `5m` | How long an answer is kept at most, such as `10m`. At most `1h`. `0s` keeps none |

## Development

```sh
make build
make test
```
