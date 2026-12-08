# deployment-source-workflows

Tells the [deployments](../deployments/README.md) plugin what was deployed where from workflow runs: the runs of each catalog Workflow that says `spec.deployment` are deployments, read from whichever workflow engine (`workflow.v1`) runs it, such as [workflow-dagu](../workflow-dagu/README.md). One plugin serves every engine; a deploy tool that is not a workflow engine, such as Argo CD, has a deployment source of its own.

## Features

- Any workflow engine: a Workflow says which engine runs it, and this plugin asks that engine.
- A Workflow opts in with `spec.deployment`, naming the form fields that hold the version, the revision and the environment.
- A run that deploys a component to an environment is the deployment of the component's instance there.
- A run counts only for an entity its Workflow may be started for, so a run cannot pass itself off as another service's deployment.
- A new deployment shows in about a second: answers are dropped when a run or entity they were made of changes.
- Who may see deployments is its own permission, `deployment-source.history.read`: seeing them needs neither the runs' logs nor their other parameters.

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

A person sees an entity's deployments when they may read the entity and hold `deployment-source.history.read` on it. Grant it where entity reads are granted, or more narrowly.

The engines are read as the plugin, not as the person, so a person who may see deployments need not read every run: core makes the plugin's calls as the service account `serviceAccount` binds to it, or, without one, as the plugin itself, `plugin:default/<name>`. Grant that account (a ServiceAccount catalog entity, owned by the team that runs the plugin) or the plugin (`plugins: [deployment-source-workflows]` in a RoleBinding) `workflow.run.read` and `catalog.entity.read` on the entities whose deployments are shown: the plugin reads an entity as it may see it to tell whose deployment a run is, and answers `503 plugin_not_granted` for one it may not read. The person's permission check names the entity by ref, and the permission provider reads it in full. An engine that refuses it shows as a warning in the answer.

## Keeping answers

An answer is kept and given to everyone who may see it, until something it was made of changes: the plugin hears every engine's `workflow.run.changed.v1` (workflow.v1's own event) and the catalog's entity changes through core's event hub, and drops the answers made of that run's Workflows or entity, or of that entity; a Workflow changing drops them all. A new deployment shows in about a second. `cacheTTL` bounds how long one is kept all the same, a resync for a change it missed; while the plugin cannot hear changes, such as while core restarts, it keeps none longer than 15s, and its status says so (`Watching`). An answer with warnings, when an engine could not be read, is not kept. Each drop is told to the tabs that showed the answer, the entity's and, for an instance, its component's grid, as deployment-source.v1's `deployment-source.deployment.changed.v1` to the entity's owners and, for a run, to whoever started it and its Workflows' owners (as the engine's own event), so an open Deployments tab shows the change without a reload.

## Configuration

| Key | Default | Description |
|---|---|---|
| `cacheTTL` | `5m` | How long an answer about an entity is kept at most, for everyone who may see it, as a Go duration such as `10m`, at most `1h`; a change to a run or entity it was made of drops it sooner (see [Keeping answers](#keeping-answers)). While changes cannot be heard, at most `15s`. `0s` keeps none |

## Development

```sh
make build
make test
```
