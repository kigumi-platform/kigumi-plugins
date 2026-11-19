# workflows

Self-service workflows for [kigumi](https://kigumi.sadman.xyz/kigumi). Teams pick a workflow, fill in a guided form, review it and start a run, without knowing which engine runs it.

## Features

- **Workflows page:** every workflow the user may read, grouped into categories you define.
- **Guided forms:** fields split into steps, validated as you go, with a review before starting.
- **Runs automatically:** a workflow the engine starts on its own, such as on a schedule, shows that above its form: the cron, the zone, whether it is paused and the next runs, in your own time. Who may (`workflow.trigger.manage`, checked by the engine) pauses and resumes it there; the engine logs who and tells the team. Change the schedule itself where the engine keeps it, such as the DAG file.
- **Entity fields:** a field that takes catalog entities, one or several, suggested as you type from those the field's match selects and you may read.
- **Entity tab:** a Workflows tab on catalog entities, listing only the workflows meant for them, with fields filled in from the entity.
- **Runs from every engine:** a Runs tab and a card on entity pages, with the runs of all engines merged, newest first, each marked with its engine; a run's steps as a graph or timeline, their outputs and logs, and stop, retry, run again and delete for who may.
- **Any engine:** each workflow names its engine. [workflow-dagu](../workflow-dagu/README.md) runs them on Dagu, and other engines plug in the same way. The page says which, "Runs on Dagu", by the engine plugin's `title` in `kigumi.yml` (else its own), linked to the workflow in the engine.
- **Told how it ended:** the engine notifies who started a run and the workflow's team, such as [workflow-dagu](../workflow-dagu/README.md#notifications); this plugin sends nothing itself.

## Quick start

```yaml
plugins:
  - name: workflows
    run: ./kigumi-plugins/workflows/bin/workflows
  - name: workflow-dagu
    run: ./kigumi-plugins/workflow-dagu/bin/workflow-dagu
    config:
      url: http://dagu.internal:8080
```

Then add a [`Workflow`](../catalog/docs/kinds.md#workflow) to the catalog:

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata:
  name: restart-service
  title: Restart a service
spec:
  type: operations
  owner: platform
  engine: workflow-dagu
  workflow: restart-service      # the engine's own workflow, here a Dagu DAG
  steps:
    - title: Details
      fields: [SERVICE, ENV, REASON]
```

The form's fields come from the engine. `steps` puts them on pages. Fields in no step go on a last page.

## Entity fields

`spec.fields` makes a field take catalog entities rather than text: the
form suggests the entities the field's `entity` match selects, among those
the user may read, and shows the chosen ones as chips. The engine's field
must be text; the run gets full refs, comma-separated when `multiple`.

```yaml
spec:
  fields:
    ENVIRONMENT:
      entity: {kinds: [environment]}
    NOTIFY:                          # people and teams, no bots, up to 5
      entity:
        kinds: [user, group]
        not: [{types: [bot]}]
      multiple: true
      maxItems: 5                    # 1 to 50; 10 when left out
    SERVICE:
      entity:
        kinds: [component]
        types: [service, website]
        annotations: {pagerduty.com/service-id: "*"}  # with the annotation, any value
```

| Field | Description |
|---|---|
| `entity` | The entities it takes: `kinds` (kind refs, 1 to 20; a ref typed without a kind takes the first), `types` (`spec.type`, exactly), `annotations` (a value, or `"*"` for any), and `not`, entries whose entities are left out. Every part given must hold. Required. |
| `multiple` | Several entities, comma-separated. |
| `maxItems` | How many a multiple field takes, 1 to 50, 10 when left out. |

The suggestions come from the catalog as the user reads it, so an entity
they may not read is never offered; a ref they type is taken as it is. The
engine checks the refs again when the run starts, as workflow.v1 asks: an
entity they may not read, or that the match does not select, refuses the
run, saying which. It gives the policy the entities in full, as
`context.fields` and in `context.entities`, so a rule can tell where a run
promotes to from where it promotes from.

## How a run starts

```mermaid
sequenceDiagram
    autonumber
    box rgba(14,165,233,0.08) Client
        actor U as User
    end
    box rgba(22,163,74,0.08) Workflows
        participant W as workflows
        participant E as workflow-dagu
    end
    box rgba(100,116,139,0.08) External
        participant D as Dagu
    end

    U->>W: open a workflow
    W->>E: fields (workflow.v1)
    E->>D: DAG params
    E-->>W: form fields
    U->>W: fill in, review, start
    W->>E: start run with values (and entity)
    E->>E: check workflow.run.start, validate values
    E->>D: start run with labels
    E-->>W: link to the run
    U->>W: Runs tab on the entity
    W->>E: runs of the entity (listRuns, every engine)
    E->>D: runs with the entity's labels
```

## Categories

`spec.type` is a short ID such as `cicd`. `categories` decides how the Workflows page groups them:

```yaml
config:
  categories:
    - {type: scaffold, title: Scaffold}
    - {type: cicd, title: CI/CD}
    - {type: operations, title: Operations}
```

Sections appear in this order. Workflows of any other type, or with none, go under **Other**. Without `categories`, each type gets its own section.

## Workflows on entity pages

Turn on the entity tab for the entities you want:

```yaml
config:
  entityTab:
    match: {kinds: [component], types: [service]}
```

Each workflow says which entities it is for, and which fields to fill from them:

```yaml
kind: Workflow
spec:
  targets:
    - {kinds: [component], types: [service]}
  prefill:
    SERVICE: "{name}"
    ENV: "{labels.env}"
```

Each target is an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), such as `{kinds: [component], not: [{types: [library]}]}`. An entity any target selects is one the workflow is for; a target that is not a valid selector selects nothing.

On a matching entity, the form opens in a dialog with prefilled fields locked. A field the entity has no value for stays editable. Workflows without `targets` show only on the Workflows page. Prefills are [templates](../guides/expressions.md#templates) of the entity's fields; a template that does not parse, such as one with a misspelt field, prefills nothing and is logged.

The lock is a convenience; the engine enforces it: workflow-dagu fills a prefilled field left out and refuses a run that gives it another value, so a run started for an entity through the API cannot get around it.

The tab shows only on entities with a workflow for them that the user may read, unless the catalog's [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards) says to show it anyway, such as when workflows come and go and an empty tab is clearer than one that appears and disappears.

## Runs

The Runs tab and the card on the Overview list the runs of an entity from every workflow.v1 engine at once. The plugin asks each engine as the signed-in user, for at most five seconds, and merges the answers by when each run started (else when it was queued), newest first. Each run says which engine it is of, by the engine plugin's `title` in `kigumi.yml`, the same name the workflow page shows. The tab pages through all of them with one cursor, so no run comes twice or is missed.

The plugin decides nothing: each engine checks that the user may read the entity's runs and that a run is the entity's, and offers a run only the actions the user may take. An engine that keeps no runs to show is simply left out. One that fails or is too slow is named above the list ("Jenkins did not answer"), and the rest is shown.

```yaml
config:
  runs:
    match: {kinds: [component, workflow], not: [{types: [library]}]}
```

By default the card and tab are on components and workflows. As with the catalog's [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards), they show only on entities some engine has runs of. A run opens in a dialog over the tab, at `#run=<engine>/<run id>`; starting a workflow from its form links there when the engine says how, rather than to the engine.

## Configuration

| Key | Default | Description |
|---|---|---|
| `categories` | none | Sections of the Workflows page, in order: `type` and `title` |
| `runs.match` | `{kinds: [component, workflow]}` | Entities that get the runs card and the Runs tab: an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not` (needs a catalog that applies `not`; an older one gets neither) |
| `entityTab.match` | no tab | Entities that get the tab: an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not`, a list of matches of entities to leave out, such as `[{types: [library]}]` (needs a catalog that applies `not`; an older one gets no tab) |

## Development

```sh
make build
make test
```
