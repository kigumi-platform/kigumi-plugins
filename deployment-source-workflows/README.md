# deployment-source-workflows

Tells the [deployments](../deployments/README.md) plugin what was deployed where from workflow runs: the runs of each catalog Workflow that says `spec.deployment` are deployments, read from whichever workflow engine (`workflow.v1`) runs it, such as [workflow-dagu](../workflow-dagu/README.md). One plugin serves every engine; a deploy tool that is not a workflow engine, such as Argo CD, has a deployment source of its own.

## Features

- Any workflow engine: a Workflow says which engine runs it, and this plugin asks that engine.
- A Workflow opts in with `spec.deployment`, naming the form fields that hold the version, the revision and the environment.
- A run that deploys a component to an environment is the deployment of the component's instance there.
- A run counts only for an entity its Workflow may be started for, so a run cannot pass itself off as another service's deployment.
- Who may see deployments is its own permission, `deployment.history.read`: seeing them needs neither the runs' logs nor their other parameters.

## Quick start

```yaml
plugins:
  - name: deployment-source-workflows
    run: ./kigumi-plugins/deployment-source-workflows/bin/deployment-source-workflows
    serviceAccount: deployment-source-workflows
```

The Workflow whose runs are deployments:

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: deploy-service
spec:
  engine: workflow-dagu
  targets:
    - kinds: [component]
  deployment:
    version: VERSION        # the form field holding the version deployed
    revision: GIT_SHA       # optional: the commit
    environment: ENVIRONMENT # optional: an Environment field
```

## Whose deployment

A run of a deploy Workflow is a deployment of the entity it was started for, as the engine reports it (`entity` on the run), else of the entity whose labels it carries. When the Workflow names an `environment` field and the run's value is an Environment one of that entity's instances is in, it is that instance's deployment instead. The Workflow's `targets` must select that entity, or the run is no one's deployment. A run without the version field shows as version `unknown`. Skipped runs are left out; queued, waiting and running ones are in progress.

## Permissions

A person sees an entity's deployments when they may read the entity and hold `deployment.history.read` on it. Grant it where entity reads are granted, or more narrowly.

The engines are read as the service account `serviceAccount` binds to the plugin, not as the person, so a person who may see deployments need not read every run. Give the account (a ServiceAccount catalog entity) `workflow.run.read` and `catalog.entity.read` on the entities whose deployments are shown. Without a bound account the plugin answers 503, and its status says why.

An answer is kept for `cacheTTL` and given to everyone who may see it; a new deployment shows within that time. An answer with warnings, when an engine could not be read, is not kept.

## Configuration

| Key | Default | Description |
|---|---|---|
| `cacheTTL` | `15s` | How long an answer about an entity is kept, for everyone who may see it, as a Go duration such as `30s`, at most `10m`. `0s` keeps none |

## Development

```sh
make build
make test
```
