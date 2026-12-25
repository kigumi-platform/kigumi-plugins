# workflows

Self-service workflows for [kigumi](https://kigumi.sadman.xyz/kigumi). Teams pick a workflow, fill in a guided form, review it and start a run, without knowing which engine runs it.

## Features

- **Workflows page:** every workflow the user may read, grouped into categories you define.
- **Guided forms:** fields split into steps, validated as you go, with a review before starting.
- **One job per page:** a workflow's page on the Workflows page is its form, for starting a run. Operating the workflow happens on its catalog page: the **Runs** tab for how its runs went, the **Triggers** tab for what starts them. The form only says, in a line, that the workflow also runs on its own, linking to the tab.
- **Triggers tab:** on every Workflow's catalog page, one table: each trigger, what starts it, its state and its last decision. The engine's schedules show their cron, zone and next runs, in your own time; the Workflow's own repository, image and run triggers, what they listen to. Open a trigger for what it decided about each change, a week of it, the changes that started nothing first: why a push didn't deploy. Pull requests from forks waiting for approval are one line above it, and the tab's badge counts them.
- **Pausing is the engine's:** pause a workflow in its engine. The tab shows it paused there, and its own triggers start nothing until it's resumed. kigumi keeps no pause of its own.
- **Approvals are the engine's:** a step of the engine's workflow that waits for a person shows on the Runs tab with Approve and Reject, the prompt, the values it asks for and what to review. The waiting step pulses. The Runs tab's badge counts the runs waiting for your approval. See [Runs waiting for approval](#runs-waiting-for-approval).
- **Entity fields:** a field that takes catalog entities, one or several, suggested as you type from those an entity selector selects and you may read, with `me` and `my-groups` as the user starting the run.
- **Entity tab:** a Workflows tab on catalog entities, listing only the workflows meant for them, with fields filled in from the entity.
- **Runs from every engine:** a Runs tab and a card on entity pages, with the runs of all engines merged, newest first, each marked with its engine; a run's steps as a graph or timeline, their outputs and logs, and stop, retry, run again and delete for who may.
- **Any engine:** each workflow names its engine. Each engine is a workflow.v1 plugin, and they all plug in the same way. The page says which, "Runs on <engine>", by the engine plugin's `title` in `kigumi.yml` (else its own), linked to the workflow in the engine.
- **Told how it ended:** the engine notifies who started a run and the workflow's team, as its own README says.
- **Told what waits:** the workflow's team hears through notify.v1 when a pull request from a fork waits for approval (`fork-pull-request-waiting`), linked to the Triggers tab, and from the engine when a run waits at a step, as the engine's README says. Without notify.v1, the tabs and their badges still show them.
- **Run gate:** a run asks first, from its engine, whether it may go on: one its schedule starts is skipped while the Workflow's `spec.suspend` holds, and any is skipped while a policy denies `workflow.run.start`, such as a change freeze. See [Run gate](#run-gate).

## Quick start

```yaml
plugins:
  - name: workflows
    run: ./kigumi-plugins/workflows/bin/workflows
  - name: my-engine                 # any workflow.v1 engine plugin
    run: ./bin/my-engine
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
  engine: my-engine
  workflow: restart-service      # the engine's own workflow
  steps:
    - title: Details
      fields: [SERVICE, ENV, REASON]
```

The form's fields come from the engine. `steps` puts them on pages. Fields in no step go on a last page.

## Entity fields

`spec.fields` makes a field take catalog entities rather than text: the
form suggests the entities the field's `entity` selects, among those the
user may read, and shows the chosen ones as chips. The engine's field must
be text; the run gets full refs, comma-separated when `multiple`.

`entity` is an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors),
the same one every match in kigumi takes, with `kinds` required (1 to 20; a ref typed without a
kind takes the first). So a field can pick by kind, type, lifecycle, tier,
namespace, name, tag, label, annotation, owner, system, environment,
relation, a `spec` or `metadata` field, problems, and leave some out with
`not`. `me` and `my-groups` in `owners` and `relations` are the user who is
starting the run.

```yaml
spec:
  fields:
    ENVIRONMENT:
      entity: {kinds: [environment], tiers: [production, staging]}
    NOTIFY:                          # people and teams, no bots, up to 5
      entity:
        kinds: [user, group]
        not: [{types: [bot]}]
      multiple: true
      maxItems: 5                    # 1 to 50; 10 when left out
    SERVICE:                         # services of the user's teams, with no errors
      entity:
        kinds: [component]
        types: [service, website]
        owners: [my-groups]
        problems: no-errors
        annotations: {pagerduty.com/service-id: "*"}  # with the annotation, any value
    TEAM:                            # a group the user is a member of
      entity:
        kinds: [group]
        relations: [{type: hasMember, targets: [me]}]
```

| Field | Description |
|---|---|
| `entity` | The entities it takes: an entity selector with `kinds`. Required. |
| `multiple` | Several entities, comma-separated. |
| `maxItems` | How many a multiple field takes, 1 to 50, 10 when left out. |
| `requires` | A permission the user must hold on each entity they pick, such as `workflows.field.use`; see [Only what the user may use](#only-what-the-user-may-use). |
| `discover` | Also entities the user may only find, not read; see [Entities the user may only find](#entities-the-user-may-only-find). Not with `requires`. |

### The picker

The [Pickers guide](../guides/pickers.md#workflow-entity-fields) shows entity fields and the selectors they take.

A field may also have `where`, an entity selector whose strings are templates filled in for each run, from the entity the run is for, from the values of other fields (`owners: ["{values.TEAM}"]`) and from the entities those fields hold, one hop (`names: ["{entities.SERVICE.spec.environment|name}"]`, read as the user); the [Pickers guide](../guides/pickers.md#fields-that-depend-on-others) has the rules. The form gives such a field's picker `depends` (the names of those fields, in the form's `entity.depends`), and each request carries their values as `values`. While the where cannot be filled in the picker offers nothing and says why in a `notice`, such as "Choose TEAM first" (it names a field as the Workflow does, not by the form's label, which the engine owns). Its lookup uses the same filled selector, so a value no longer offered is missing. A form shows one page at a time, so a field that depends on one from another page gets its value as a hidden control.

The plugin provides the [`picker.v1`](../../kigumi/spec/capabilities/picker.v1/openapi.yml)
picker `field`, which the form draws as `<kigumi-picker source="workflows/field">` (the
plugin's name, then `field`). Its parameters:

| Parameter | |
|---|---|
| `workflow` | The Workflow, as a ref such as `workflow:default/restart-service`. A Workflow the user may not read has no picker (`404 picker_not_found`). |
| `field` | The entity field's name in `spec.fields`. |
| `values` | Repeated `NAME=value` pairs: what the form has in the fields the field's `where` takes the value of, or reads the entity of (`NAME=` for an empty one); other names are ignored. The picker reads each such entity as the user. At most 20 pairs, each value at most 4096 bytes; a malformed or repeated pair is `400 bad_param`. |
| `target` | The entity the form is for, as a ref, when it is for one. Checked to be a ref. A field with `where` fills it in from the target; a field with `requires` reads it, as the user and in full, for the check's context, and answers `400 bad_param` for one they may not read. |

`suggest` asks the catalog (`queryEntities`) as the user with the field's
selector, so the catalog applies all of it, `tiers`, `problems`, `me` and
`my-groups` included, and ranks the search, pages with its cursor and
answers only what the user may read. It asks for the user's
[starred entities](../catalog/README.md#starred-entities) first (`starred`),
which the rows mark `starred`, so the form lists them under Starred. Each
row is the one the catalog's own entity picker shows (`rows`): the entity's
name and ref, its kind, its tier and lifecycle as badges, its count of
problems, its owner, system, environment and description named as the user
may see them, and its page, so a field's rows read exactly as the catalog's.
`lookup` names the values
already in the form, such as ones the entity filled in; a value that is not
there, that the user may not read or that is not a ref is `missing`, the
same for each. An entity the user may read that the field does not take now
(another kind, its filter, its `where`, or a field it waits on) is named
disabled, "Not offered here", as picker.v1 has it: the form keeps its name,
and the engine refuses it when the run starts.

The picker only suggests. The engine checks again when the run starts, as
workflow.v1 asks: it reads each ref as the user and asks the catalog, as the
user and with the field's selector narrowed to that entity's namespace and
name (`sdk/go/workflowfields`), so a value is taken exactly when the picker
offered it, tiers and `my-groups` included. An entity the user may not read,
or that the selector does not select, refuses the run, saying which. The
engine gives the policy the entities in full, as `context.fields` and in
`context.entities`, so a rule can tell where a run promotes to from where it
promotes from.

### Only what the user may use

A selector says which entities a field takes; `requires` says which of those
the user may use. Give a field a permission name, and each entity they pick
must pass it, checked as them with the entity as the resource (type
`catalog-entity`, its ref, the entity in full) and the context `workflow`,
the Workflow in full, `field`, the field's name, and `target`, the entity the
run is for in full, left out when there is none. The plugin declares
`workflows.field.use` for it, and a [policy](../permission-rbac/docs/policies.md)
decides; this demo lets developers use every Environment but a production one:

```yaml
spec:
  fields:
    ENVIRONMENT:
      entity: {kinds: [environment]}
      requires: workflows.field.use
```

The `field` picker asks `permission.v1` once for each page of rows, as the
user, with the very question the engine asks (`Field.Check` of
`sdk/go/workflowfields`), and lists a row they may not use with `disabled`,
"You don't have permission to use this here": they see it exists and cannot pick it. `lookup`
says the same of a value the form kept, so one they may not use shows why it
will be refused. The reason never names a rule. If `permission.v1` cannot
answer, every row is disabled, "Permissions can't be checked right now", and the
picker still answers: nothing is offered that was not checked. Where nobody
provides `permission.v1`, permissions are off and nothing is disabled.

The picker only shows it. The engine checks every value again when the run
starts and when it is retried or run again, and refuses a value the user may
not use, saying `you don't have permission to use <ref> for this field`; a check it cannot get
answered refuses the run too.

### Entities the user may only find

Some fields name what the user cannot read yet, such as the component they
ask access to. A field that says `discover` also takes entities the user may
only find (the catalog's `catalog.entity.discover`), and the permission
decides, as the user, who finds which: without it they find none.

```yaml
spec:
  fields:
    COMPONENT:
      entity: {kinds: [component]}
      discover: true
```

The `field` picker asks the catalog with `discover` and lists such an entity
as the catalog answers it: a limited row with only what finding shows (its
ref, name or title, kind and owner), which the element tags "Limited". It is
found only as the catalog's list finds it, by `kinds`, `namespaces`,
`names` and `owners` and what is typed in its name or title, so a field narrowed by
anything else offers only what the user may read. `lookup` names a kept one
the same way. The page cannot ask for it: the picker takes no `discover` parameter.

The engine takes such a value through the same question (`Resolve` of
`sdk/go/workflowfields`), reads the entity in full only for the permission
check, and gives the run its full ref, as for any value, and nothing more of
it. An engine can log the run's start with the refs the user could only
find. `requires` is refused with `discover`, as it is asked of
the entity in full. This demo's Request access offers every component.

A form in the entity page's dialog draws the picker as the workflow's own page
does: the dialog's frame runs `<kigumi-picker>`, and the page makes its calls
as the user.

## Picker fields

A `picker` field takes what any picker offers, such as a cloud region from [picker-static](../picker-static/README.md), instead of entities:

```yaml
spec:
  targets:
    - {kinds: [component]}
  fields:
    REGION: {picker: {name: region}, multiple: true, maxItems: 3}
    SIZE:
      picker:
        source: picker-static/sizes
        params: {lifecycle: "{spec.lifecycle}"}   # from the entity the run is for
```

- The form draws the field with the field's own picker, its parameters filled in from the entity. When the entity has nothing for one, the field takes nothing and says why.
- The engine asks the picker about each value when the run starts, as the user, and refuses what it wouldn't offer. See the [pickers guide](../guides/pickers.md#workflow-picker-fields).
- [Checks](#checks) report a picker that isn't there, a parameter its listing doesn't declare, a parameter the picker keeps for itself, and a template that reads the entity of a Workflow without `spec.targets`. A provider that can't be asked isn't judged.

The plugin lists pickers to check them, so it declares `picker.v1` as optional. This demo's Add a cache has both kinds.

## How a run starts

```mermaid
sequenceDiagram
    autonumber
    box rgba(14,165,233,0.08) Client
        actor U as User
    end
    box rgba(22,163,74,0.08) Workflows
        participant W as workflows
        participant E as engine plugin
    end
    box rgba(100,116,139,0.08) External
        participant D as Engine
    end

    U->>W: open a workflow
    W->>E: fields (workflow.v1)
    E->>D: workflow params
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

## Triggers

A Workflow's `spec.triggers` start its runs when something changes ([Workflow kind](../../kigumi/docs/catalog-entities.md#workflow-triggers)):

- a repository: a push to a branch, a pull request or a tag
- a registry: an image pushed ([Image triggers](#image-triggers))
- another Workflow: one of its runs ended ([Chaining Workflows](#chaining-workflows))
- a tool: a delivery event, such as a service deployed ([Event triggers](#event-triggers))

Repository changes come first here; the rest works the same way. The [scm plugin](../scm/README.md) hears of the change from the git host and publishes it; this plugin decides which triggers it matches and starts their runs through the Workflow's engine:

```yaml
spec:
  triggers:
    - name: build-on-main
      serviceAccount: ci-builder          # who the runs start as
      repository:
        ref: acme-platform
        push:
          branches: {include: [main]}
          paths: {include: [services/**], exclude: ["**/*.md"]}
      target: matchedEntities             # one run per service whose folder changed
      with:
        BRANCH: "{trigger.ref}"
        SERVICE: "{name}"
```

A run starts as the trigger's service account, never as the plugin. Both the operator and the account's team agree to that:

1. kigumi.yml lets the plugin take on accounts: `assumeServiceAccounts: true` in its `plugins[]` entry.
2. The account names the plugin in `spec.assumableBy: [workflows]`.
3. The account has the Workflow's owner. The plugin checks this, so one team cannot start runs as another team's account.
4. The account holds `workflow.run.start` and `workflow.run.read` on the Workflow and can read the Repository and every entity a run is for; `workflow.run.stop` for `cancelPrevious`, and `scm.status.create` on the Repository for `reportStatus`. The engine checks the start as for a person, with `context.trigger` `repository`, so a change freeze on `workflow.run.start` holds these runs back too.

The plugin itself reads the Workflows with triggers, their owners, the service accounts they name and the Repositories they follow. On a closed catalog, grant it `catalog.entity.read` on those kinds; a ref it can't read is hidden from it, and the trigger's Workflow shows `TriggersReady` false with the reason:

```yaml
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: workflows-reads-triggers}
spec:
  role: plugin-reader          # a Role with catalog.entity.read
  plugins: [workflows]
  resources: {types: [catalog-entity], kinds: [workflow, group, user, serviceaccount, repository]}
```

Each change is read from the scm plugin's event log, in order, at a cursor kept in the data directory. Core's events only wake the plugin, and it reads the log every 30 seconds anyway. A change heard while the plugin was down is still started, as long as the scm plugin still keeps it (a day). A run's id is made from the change, the Workflow, the trigger and the entity, so a change read twice starts its run once. The first time the plugin starts, changes from before it started start nothing; one made after does, even if the plugin reads it only later, such as once the catalog has every source. After a gap longer than the scm plugin keeps, the plugin starts over from then.

When the engine, the catalog or core can't be reached, the change, or the end of a run a `workflowRun` trigger follows, waits and is tried again for about two minutes; then the decision is `StartFailed`. A trigger's later changes wait behind it, so they are decided in order, while other triggers go on. What waits is kept in `trigger-state.json`, so a restart, also in the middle of a start, loses none.

A run that waited, for its `debounce`, an earlier run or its engine, is checked again before it starts: its trigger, service account and owner, suspending, pausing and what the account can see. At most 200 changes and 200 runs wait for a trigger.

### Decisions

Every decision about a change of the trigger's repository is kept for 7 days in the data directory: the trigger, the change (branch or tag, commit, pull request, the git host's login of who made it; for an image, its URL, tag and digest), the entity, the result and the reason. For a delivery event it keeps the entity it is about, its outcome and its environment, which only readers who can read the entity and hold `cdevents.event.read` on it see. A change of a kind the trigger takes none of is only counted, and so is an event about an entity it doesn't select or its account can't see. Read a Workflow's decisions, newest first, as anyone who can read it:

```sh
curl -H "Authorization: Bearer $KIGUMI_API_TOKEN" \
  "$KIGUMI_SERVER/api/workflows/workflows/default/build-service/triggers/activity?limit=20"
```

Add `result` (`started`, `waiting`, `failed` or `skipped`, repeated for several) and `trigger` (its name) to see only those. A decision without a message of its own gets one for its reason.

The answer is `{items, nextCursor?}`; pass `cursor` for the next page.

<!-- reasons: tied to reasons in triggers.go -->
| Reason | Result | Meaning |
|---|---|---|
| `Started` | started | The run started, or one with its id already had |
| `NotListening` | skipped | The trigger takes no change of this kind (counted, not kept) |
| `Deleted` | skipped | The branch or tag was deleted |
| `Branch` | skipped | A branch its `branches` leave out |
| `Tag` | skipped | A tag its `tags` leave out |
| `Action` | skipped | A pull request action its `actions` leave out |
| `Labels` | skipped | A pull request whose labels its `labels` leave out |
| `Draft` | skipped | A draft pull request, with `drafts: skip` |
| `Fork` | skipped | A pull request from a fork, with `forks: ignore` |
| `ForkNeedsApproval` | waiting | A pull request from a fork, with `forks: approve`: it waits for someone to approve it (see [Pull requests from forks](#pull-requests-from-forks)) |
| `ApprovalRefused` | skipped | Someone refused the runs |
| `SkipMarker` | skipped | The newest commit's message holds one of its `skipMarkers` |
| `Paths` | skipped | None of the files changed match its `paths` |
| `UnknownPaths` | skipped | The files changed aren't known in full, with `onUnknownPaths: skip` |
| `Condition` | skipped | Its `when` is false |
| `ConditionFailed` | failed | Its `when` couldn't be worked out, such as a field of `entity` the entity doesn't have |
| `RunStatus` | skipped | `workflowRun`: the run it follows ended as its `statuses` leave out |
| `Entities` | skipped | `event`: the trigger doesn't select the entity the event is about (counted, not kept) |
| `EntityNotReadable` | skipped | `event`: the account can't read the entity the event is about (counted, not kept) |
| `EventNotReadable` | failed | `event`: the account lacks `cdevents.event.read` on an entity the trigger selects (counted; the Workflow's status says so, without the event) |
| `NoEntities` | skipped | `matchedEntities`, but no entity the Workflow targets holds a changed file |
| `FanOut` | failed | More entities than `fanOut.max`: no runs started |
| `Paused` | skipped | The engine has the workflow paused |
| `Suspended` | skipped | The Workflow's `spec.suspend` holds |
| `Debounced` | waiting | It waits its `debounce` for newer changes |
| `Queued` | waiting | `concurrency: queue`: a run of the same key, for an older change, is still going |
| `Superseded` | skipped | A newer change came while it waited, within its `debounce` or for approval |
| `Withdrawn` | skipped | The pull request from a fork closed or merged while it waited for approval; or what waited wasn't a fork's pull request |
| `RateLimited` | failed | The trigger started its `rateLimit` of runs in the last minute, or 200 of its runs wait already |
| `AccountNotAllowed` | failed | The account doesn't exist, can't be taken on (`assumableBy`, `assumeServiceAccounts`), or isn't the Workflow owner's |
| `RepositoryNotReadable` | failed | The account can't read the Repository |
| `Denied` | failed | The engine refused the run, such as for `workflow.run.start` or a value of `with` its form refused |
| `StartFailed` | failed | The engine, the catalog or core couldn't be reached for two minutes |
| `WorkflowNotReady` | failed | The engine has no such workflow, or can't show it to the account |
<!-- /reasons -->

The last failed decision of each trigger is the Workflow's `TriggersReady` condition on its catalog page, a warning, until the trigger next starts a run. The plugin's own `RepositoryEvents` condition says whether it reads the scm plugin's events, `ImageEvents` the registry plugin's and `DeliveryEvents` the events tools send (`NotInstalled` without a plugin that takes them in).

### Conditions, labels and limits

A trigger can say more about which changes start runs:

```yaml
    - name: check-pull-requests
      serviceAccount: ci-builder
      repository:
        ref: acme-platform
        pullRequest:
          branches: {include: [main]}
          actions: [opened, synchronize, reopened, ready_for_review, labeled]
          labels: {include: ["ci:*"], exclude: [do-not-build]}
      when: '!trigger.actor.endsWith("[bot]") && !trigger.title.startsWith("WIP")'
      debounce: 30s
      rateLimit: {perMinute: 30}
```

- `labels` matches a pull request's labels: with `include`, one label must match; with `exclude`, none may. `labeled` and `unlabeled` are actions of their own, so adding a label can start a run.
- `when` is a [CEL](../guides/expressions.md) expression that must be true. It has `trigger`, the change: `event`, `ref`, `sha`, `actor`, `files` (every file changed), and for pull requests `number`, `title`, `labels`, `source` and `draft`; for `workflowRun`, `run`, `workflow` and `status`; for `event`, the fields under [Event triggers](#event-triggers). With `matchedEntities` or `event` it also has `entity`, the entity the run is for or the event is about, and is asked for each. Every key is there even when empty.
- `debounce` waits after a change, 5s to 1h: a newer change of the same concurrency key meanwhile replaces it, so a burst of pushes starts one run.
- `rateLimit` is the most runs the trigger starts in a minute, 30 when left out: a guard against a loop of triggers starting each other, or a flood of changes. Past it, changes start nothing and the Workflow's status says so.

### Chaining Workflows

A `workflowRun` trigger starts a run when a run of another Workflow ends, to build, then deploy:

```yaml
    - name: deploy-after-build
      serviceAccount: ci-deployer
      workflowRun:
        workflow: build-service
        statuses: [succeeded]           # the default
      with:
        BUILD_RUN: "{trigger.run}"
```

Engines tell of runs' changes; the plugin reads the followed run as the trigger's account, which needs `workflow.run.read` on the followed Workflow, and decides once it ended. Runs that ended while the plugin was away are caught up on from the followed Workflow's newest runs. `{trigger.run}`, `{trigger.workflow}` and `{trigger.status}` fill `with`.

### Image triggers

A trigger can start runs when an image is pushed to a registry. The [registry plugin](../registry/README.md) hears of it and publishes it; the image is a `Repository` of `type: oci`:

```yaml
triggers:
  - name: deploy-on-release
    serviceAccount: ci-deployer
    repository:
      ref: payments-api-image          # spec.url: oci://harbor.example.com/payments/api
      image:
        tags: {include: ["v*"], exclude: ["*-rc*"]}
    concurrency: {policy: queue}       # one deploy of each tag at a time
    with:
      IMAGE: "{trigger.image}@{trigger.digest}"
      VERSION: "{trigger.tag}"
```

A run gets `{trigger.image}` (the `oci://` URL), `{trigger.tag}`, `{trigger.digest}` and `{trigger.registry}`. Deploy by the digest: a tag pushed again can point somewhere else. Docker Hub and Quay send no digest, so resolve the tag in the run first.

An image trigger needs `repository.ref`, starts one run, and isn't with `push`, `pullRequest`, `tag` or `target: matchedEntities`. `when`, `debounce`, `rateLimit`, `concurrency` and pausing work as for any trigger; its concurrency key is the tag. A tag its `tags` leave out is `Tag`.

The plugin reads the registry plugin's event log as itself, so it also needs `registry.event.read` (see [Argo Events and other forwarders](#argo-events-and-other-forwarders)).

### Event triggers

A trigger can start runs when a tool sends a delivery event about an entity, whichever tool it is. The [event-intake plugin](../event-intake/README.md) takes them in, as CDEvents or through an `IncomingWebhook`:

```yaml
triggers:
  - name: verify-after-deploy
    serviceAccount: ci-deployer
    event:
      types: [service.deployed]
      entities: {kinds: [component], within: [group:default/payments]}
    when: 'trigger.environment == "production"'
    with:
      SERVICE: "{trigger.entity}"
      VERSION: "{trigger.artifactId}"
```

The types are `pipelinerun.finished`, `taskrun.finished`, `change.merged`, `artifact.published`, `service.deployed`, `testsuiterun.finished`, `incident.detected` and `incident.resolved`.

**Which entities.** `entities` is an entity selector. To start each run for the entity instead, in its Workflows tab, use the Workflow's `targets`:

```yaml
targets: [{kinds: [component], types: [service]}]
triggers:
  - name: gather-logs
    serviceAccount: ci-support
    event: {types: [incident.detected]}
    target: matchedEntities
```

With both, an event has to be about an entity both select. `me` and `my-groups` select nothing here.

**What the account needs.** It must read the entity and hold `cdevents.event.read` on it, besides `workflow.run.start`. Without them the event starts nothing.

**What a run is told.** `with` and `when` have `trigger.event` (the type), `eventId`, `entity`, `outcome`, `name`, `environment`, `artifactId`, `url`, `repositoryUrl` and `description`; those the event has none of are empty. A `service.deployed` event usually has no `outcome`: it tells of a deploy that succeeded. `when` and `KIGUMI_TRIGGER` also have `trigger.data`, the event in full, such as `trigger.data.subject.content`. With `event`, templates and `entity` are of the entity the event is about.

What a tool sent is its own text. In a Dagu step's `script`, use it as a quoted variable, `"${ENVIRONMENT}"`, never inside `eval` or an unquoted command.

**One at a time.** The concurrency key `ref` is the entity with the event's type, environment and name, so a deploy to staging never replaces a waiting one to production. An event sent twice with the same id starts one run. A run that deploys, on a trigger for deployments, starts itself again: narrow it with `when`; `rateLimit` stops the loop if you don't.

There is no commit to report on, so `reportStatus` isn't for these triggers.

The plugin reads the events as itself, so it also needs `cdevents.event.read` (see [Argo Events and other forwarders](#argo-events-and-other-forwarders)).

### Pausing

Pause a workflow in its engine: the engine keeps it, and kigumi only reads it. Before a trigger starts a run, the plugin reads the workflow from its engine as the trigger's account; while the engine has it paused, the trigger starts nothing and its decision says `Paused`. The Triggers tab shows it paused in the engine. To stop a trigger for good, change the Workflow.

### Concurrency

A trigger's `concurrency` says what happens when a change comes while a run it started for an older change, with the same key, is still going. The key is the branch or tag (`ref`, the default; a pull request's number for pull requests), the entity (`entity`), or both (`ref+entity`). Runs one change starts for several entities never wait for each other.

| `policy` | What happens |
|---|---|
| `queue` (default) | The newer run waits (`Queued`) and starts when the older ends. Of several waiting, only the newest change runs; the others are `Superseded`, like Azure DevOps' `batch` |
| `cancelPrevious` | The older run is stopped (`cancel`, as its account, which needs `workflow.run.stop`) and the newer starts. An engine that can't stop it makes the newer wait, as `queue` |
| `allow` | Both run |

The plugin follows the runs it started: when the engine tells of a run's change (`workflow.run.changed.v1`), and every 30 seconds, it reads them as their account, which needs `workflow.run.read`. Runs and waiting runs are kept in `trigger-state.json` in the data directory, so a restart forgets none. This is about which runs start, not about load: the scm plugin takes bursts of webhooks into its spool.

### Commit statuses

With `reportStatus: {enabled: true}`, a run's commit shows its status on the git host, as a check on the pull request: `pending` when it starts, then `success`, `failure` or `error` when it ends. The status is called `context`, `kigumi/<trigger>` when left out, and links to the Workflow in kigumi. The plugin reports it through the scm plugin (scm.v1 `createStatus`) as the run's account, which needs `scm.status.create` on the Repository. A status that can't be reported is logged and counted, and never fails the run.

### Approvals

An approval before a deploy, as for a release, is a step of the engine's workflow: the run starts, waits at the gate, and goes on when someone approves it. The engine keeps the wait, so a run stopped or deleted there has nothing left to approve. See [Runs waiting for approval](#runs-waiting-for-approval).

### Pull requests from forks

A pull request from a fork runs code nobody in the team reviewed. With `forks: ignore` (the default) it starts nothing. With `forks: approve` it waits (`ForkNeedsApproval`) until someone who holds `workflows.fork-pull-request.start` on the Workflow reads the change and approves it, on the Workflow's Triggers tab or through the API:

```sh
curl -H "Authorization: Bearer $KIGUMI_API_TOKEN" \
  "$KIGUMI_SERVER/api/workflows/workflows/default/build-service/triggers/approvals"
curl -X POST -H "Authorization: Bearer $KIGUMI_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"approve": true, "reason": "Read the change"}' \
  "$KIGUMI_SERVER/api/workflows/workflows/default/build-service/triggers/approvals/<id>"
```

Or with the CLI:

```sh
kigumi workflow triggers default/build-service          # waiting approvals with their ids, then the latest decisions
kigumi workflow approve default/build-service <id> --reason "Read the change"
kigumi workflow refuse default/build-service <id> --reason "Unknown author"
```

Each decision is recorded in the audit trail first (`workflows.fork_pull_request.approve`, `workflows.fork_pull_request.deny`, with the pull request, the commit and the git host login of who pushed it); when the trail can't take it, nothing happens and the approval waits. An approved pull request starts its runs as the trigger would have, as its service account. A newer commit to the pull request replaces its waiting approval (`Superseded`), so an approval is always for the commit that was read. The pull request closed or merged withdraws it (`Withdrawn`), as does its Workflow or trigger going (`WorkflowNotReady`). It never expires: it waits until someone decides. kigumi can't tell which kigumi user pushed a commit, so keep `workflows.fork-pull-request.start` to reviewers.

### Argo Events and other forwarders

kigumi takes git changes in, and decides which Workflows run. It doesn't replace an event bus: the scm plugin receives a git host's webhooks directly, or from Argo Events, Tekton Triggers or any forwarder. Define each trigger in one place. With a forwarder, let it only pass the git host's webhooks on to the scm plugin, with no filters of its own and nothing it starts: the branches, paths and runs belong in the Workflow's `spec.triggers`.

The same holds for registries: let Argo Events only pass a registry's events on to the registry plugin.

The plugin reads the event logs as itself, so it needs `scm.event.read`; for image triggers, `registry.event.read`; and for event triggers, `cdevents.event.read`. With [permission-rbac](../permission-rbac/README.md), grant them to the plugin with `plugins`:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: workflows-read-changes}
spec:
  rules:
    - effect: allow
      plugins: [workflows]
      permissions: [scm.event.read, registry.event.read, cdevents.event.read]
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

Each target is an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), such as `{kinds: [component], not: [{types: [library]}]}`. An entity any target selects is one the workflow is for; a target that is not a valid selector selects nothing. The tab has no user, tier or problems to look at, so a target that asks for `me`, `my-groups`, `tiers` or `problems` selects nothing, and it compares kinds as written: a kind that is not built in needs its group (`policy.rbac.kigumi`, not `policy`).

On a matching entity, the form opens in a dialog with prefilled fields locked. A field the entity has no value for stays editable. Workflows without `targets` show only on the Workflows page. A target is matched here, except an entry with `tiers`, `problems`, `me`, `my-groups` or a `filter`, which only the catalog can tell: the plugin asks the catalog about that entity, as the user, with the whole entry, once a request and only when its `kinds` take the entity, as an entity field's value is asked. If the catalog cannot answer, the entry takes nothing. Prefills are [templates](../guides/expressions.md#templates) of the entity's fields; a template that does not parse, such as one with a misspelt field, prefills nothing and is logged.

The lock is a convenience; the engine enforces it: it fills a prefilled field left out and refuses a run that gives it another value, so a run started for an entity through the API cannot get around it.

The tab shows only on entities with a workflow for them that the user may read, unless the catalog's [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards) says to show it anyway, such as when workflows come and go and an empty tab is clearer than one that appears and disappears.

## Runs

The Runs tab and the card on the Overview list the runs of an entity from every workflow.v1 engine at once. The plugin asks each engine as the signed-in user, for at most five seconds, and merges the answers by when each run started (else when it was queued), newest first. Each run says which engine it is of, by the engine plugin's `title` in `kigumi.yml`, the same name the workflow page shows. The tab pages through all of them with one cursor, so no run comes twice or is missed.

The plugin decides nothing: each engine checks that the user may read the entity's runs and that a run is the entity's, and offers a run only the actions the user may take. An engine that keeps no runs to show is simply left out. One that fails or is too slow is named above the list ("Jenkins did not answer"), and the rest is shown.

```yaml
config:
  runs:
    match: {kinds: [component, workflow], not: [{types: [library]}]}
```

The list and a run's dialog update as soon as an engine publishes that a run of the entity changed (workflow.v1's live updates, heard through the page's `events`); while events arrive they ask again only every minute, in case one was lost, and as the engine's `refresh` says otherwise.

The Runs tab carries a [badge](../../kigumi/docs/plugin-development.md#badges) (badge.v1, `workflows/runs`): how many runs wait for the user's approval, in amber, asked apart however old they are; else how many of the entity's latest runs (20 per engine) are queued, waiting or running, in blue; else `failed` in red when the newest run failed; else nothing. It counts only the runs the engines show the user, and is asked again a second after an event about the entity, such as a run changing. The catalog's layout may put it on another tab, or leave it out (`badge: none`).

### Runs waiting for approval

A run that waits at a step for a person says so where it is listed and in its dialog: the waiting step pulses (still, for who asks for less motion), and the run shows what is asked, with the run's values filled in, what to review, such as a plan, for who may read its logs, and the values approving asks for. Who may (workflow.v1's `workflow.wait.use`) approves or rejects it from the row or the dialog, with a reason if they like. The plugin passes the decision to the run's engine (`POST /api/workflows/runs/<engine>/<id>/waits/<step>`), which checks the permission again with the run's context, so a policy can stop people approving their own runs, records it in the audit trail first and decides in the engine. A run no longer waiting there, stopped or decided in the engine, answers that it isn't waiting any more. kigumi keeps nothing of it: the engine has the wait, and when it gives up waiting, if it ever does.

```sh
curl -X POST -H "Authorization: Bearer $KIGUMI_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"entity": "workflow:default/receipts-deploy-dev", "decision": "approve", "inputs": {"ticket": "CHG-42"}}' \
  "$KIGUMI_SERVER/api/workflows/runs/<engine>/<run id>/waits/plan"
```

`GET /api/workflows/runs?entity=<ref>&status=waiting` lists only the waiting runs. From a terminal:

```sh
kigumi workflow waiting default/receipts-deploy-dev
kigumi workflow run approve default/receipts-deploy-dev <engine>/<run id> --input ticket=CHG-42
kigumi workflow run reject default/receipts-deploy-dev <engine>/<run id> --reason "wrong build"
```

Once decided, the run's details list its approvals: each step, approved or rejected, when, the values given and a rejection's reason, as the engine records them. Who decided is in the audit trail (`workflow.run.decide`, correlated by the run's id), since an engine knows only the plugin that called it.

By default the card and tab are on components and workflows. As with the catalog's [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards), they show only on entities some engine has runs of. A run opens in a dialog over the tab, at `#run=<engine>/<run id>`; starting a workflow from its form links there when the engine says how, rather than to the engine. There, who started it, the Workflow and each parameter that holds entity refs link to their catalog pages as [`<kigumi-entity-ref>`](../ui-shell/docs/plugin-pages.md#kigumi-entity-ref)s, which preview the entity on hover or focus with what the user may read.

## Run gate

kigumi never changes the engine to hold runs back: the engine keeps its own settings, such as whether a schedule is paused, and something else may keep those, such as git or Argo CD. Instead each run asks the gate first, from its first step, and is skipped when the gate says so. It is cooperative: a run that does not ask is not held back. To enforce it, check that the engine's workflows ask it, for example with a Kubernetes admission policy (Kyverno, ValidatingAdmissionPolicy) on Argo's CronWorkflows.

`GET /api/workflows/workflows/<namespace>/<name>/gate` answers `{allowed, reason, message, trigger, rule?, until?}`. [`kigumi workflow gate`](../../kigumi/cmd/kigumi/workflow.go) asks it and exits 0 to go on, 3 to skip, and 1 when kigumi cannot answer and `--on-error deny`; `--on-error allow` goes on then. `--on-error` has no default: each team says which way its runs fail. It tries three times, 5 seconds each. The engine's workflow runs it first, such as a precondition that skips the run when it fails:

```sh
kigumi workflow gate default/receipts-backup --run "$RUN_ID" --on-error deny
```

How the engine's workflow runs it, and where it gets its run id, is the engine's to say in its README.

The step needs `KIGUMI_SERVER` and the token of an account in `KIGUMI_API_TOKEN`, or in a file `KIGUMI_API_TOKEN_FILE` names, such as a mounted secret. In order, the gate:

1. Reads the Workflow as the caller, usually a [service account](../auth-token/README.md), which needs `workflows.gate.use` on it (403 otherwise).
2. With `run`, the run's workflow.v1 id, reads the run from the engine as the caller (`workflow.run.read`): one started in kigumi was checked as its person then, and goes on (`StartedInKigumi`). Otherwise its trigger and labels are the engine's. Without `run`, `trigger` (`schedule`, `api`, `manual`, `retry`, `rerun`, `repository`, `other`) and `label=key=value` say them, for an engine that cannot tell of its runs.
3. Skips a run its schedule started while the Workflow's [`spec.suspend`](../../kigumi/docs/catalog-entities.md) holds: `enabled`, and `until` not passed (`Suspended`). Like a Kubernetes CronJob's suspend, people may still start it.
4. Asks `workflow.run.start` about the caller, with `context.trigger`, `context.labels` and `context.entities` (each `entity=<ref>`, in full, read as the caller first): `Allowed` or `Denied`, with the deciding rule, such as `policy/change-freeze#0`. The engine asks the same permission about a person starting a run with `context.trigger` `manual` (`retry`, `rerun` for those), so one policy holds back both. permission.v1 not answering is 503, which `--on-error` decides on.

Every answer is logged (`workflow run gate`, with the Workflow, the caller, the run, the trigger, the answer and the rule), and the last one is the Workflow's `Admitted` condition on its catalog page (kept in memory: after the plugin restarts it shows again with the next answer; the engine's `LastRun` still says a run was skipped), such as "Run receipts-backup~0352…, by schedule, was skipped at 2026-12-28 02:00 UTC: workflow.run.start is denied by policy/change-freeze#0". The workflow's page shows a `spec.suspend` while it holds, marks the next runs before its `until` as skipped, and says to remove it once its `until` has passed. A suspend only works if the runs ask the gate: an engine that can tell says so as the trigger's `gated`, and when they do not, the page warns that the suspend has no effect. The schedule itself is always the engine's: kigumi shows it and never keeps one of its own.

The gate account gets only what it needs:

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

A deny with `subjects: ["*"]` matches service accounts too, so a change freeze on `workflow.run.start` holds back the scheduled runs that ask the gate, with no rule of its own. A run started in the engine itself, outside kigumi, asks with its own trigger, such as `manual`, which the policy above denies: start it in kigumi, as yourself.

| Use | Field ownership |
|---|---|
| Stop a schedule now, as in an incident | Pause it in the engine; the Triggers tab shows it paused, and the Workflow's own triggers start nothing |
| Stop a schedule for a while, reviewed | `spec.suspend` in the Workflow, in git: the gate skips its scheduled runs |
| Hold back runs organisation-wide, such as a change freeze | A policy on `workflow.run.start` with `activeDuring` a Schedule: the gate and the engine both ask it |

### Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="workflows"` ([operations](../../kigumi/docs/operations.md#metrics)):

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `workflows_gate_answers_total` | counter | `reason` (`StartedInKigumi`, `Allowed`, `Suspended`, `Denied`) | Run gate answers. A rise in `Denied` or `Suspended` is runs being skipped |
| `workflows_trigger_decisions_total` | counter | `reason` (see [Decisions](#decisions)) | What triggers decided about changes, runs that ended and delivery events. A rise in a failed reason, such as `AccountNotAllowed` or `StartFailed`, is runs that should have started |
| `workflows_trigger_events_missed_total` | counter | | Times changes or delivery events were missed: their plugin no longer kept those after the last one read. Start the runs by hand |
| `workflows_trigger_statuses_total` | counter | `result` (`reported`, `failed`) | Commit statuses reported to the git host (`reportStatus`). A rise in `failed` is checks missing on pull requests |
| `workflows_trigger_lag_seconds` | histogram | | Seconds from a change or delivery event being published to the triggers deciding about it |
| `workflows_gate_errors_total` | counter | `cause` (`catalog`, `engine`, `permission`) | Gate questions it could not answer, because that could not be asked; the runs then go by their `--on-error` |

## Checks

The plugin provides [`entity-validator.v1`](../../kigumi/spec/capabilities/entity-validator.v1/openapi.yml) for the `Workflow` kind, so a mistake that would leave a form field empty, or a workflow off an entity's tab, shows on the Workflow's catalog page, and in `kigumi catalog validate --server`, instead of on someone's form. Checks never block anything. Each problem names its field, `spec.fields.<NAME>...` for entity fields:

| Problem | Severity |
|---|---|
| An entity field the form cannot use: a name that is not one, no `entity`, kinds that are not kinds, `maxItems` outside 1 to 50, a `requires` that is not a permission name, a `where` that does not read (one problem for each field) | error |
| Entity fields whose `where` take each other's values in a circle, or more than 20 fields | error |
| An entity field's `where` that reads the entity of a field that is not an entity field of the Workflow, is `multiple`, or discovers (`{entities.X...}`) | error |
| An entity field's `where` that reads the entity the run is for (`{spec.system}`, `{name}`) in a Workflow without `spec.targets`, which is never started for one, so the field takes nothing (`spec.fields.<NAME>.where`) | error |
| A picker field the form cannot use: no `name` or `source`, a parameter that is not one or that is the caller's or the picker element's own, a template that does not parse, `entity` or its options with `picker` (one problem for each field) | error |
| A picker field whose `source` plugin does not provide pickers, has no such picker, or does not declare a parameter given (`spec.fields.<NAME>.picker...`), or is this plugin's own entity-field picker; skipped while the provider cannot be asked | error |
| A picker field's parameter that reads the entity the run is for in a Workflow without `spec.targets` (`spec.fields.<NAME>.picker.params`) | error |
| A picker field's `name` that is not a named picker the plugin can use | warning |
| A `spec.targets` entry that is not an entity selector, or that the tab can never match: a misspelt key, a `filter` that does not compile, or a kind that is not built in written without its group (`spec.targets[<i>]`), which then selects no entity | error |
| A `spec.prefill` template that does not parse (`spec.prefill.<FIELD>`), which leaves the field empty | error |
| A `spec.prefill` in a Workflow without `spec.targets`, which fills nothing | warning |
| A trigger's `with` template that does not parse (`spec.triggers[<i>].with.<FIELD>`), which leaves the field empty in its runs | error |
| A trigger's `event.entities` that is not an entity selector, or uses `me` or `my-groups` (`spec.triggers[<i>].event.entities`), which takes no event | error |
| A trigger's `when` that does not compile, or isn't true or false (`spec.triggers[<i>].when`), which starts nothing | error |
| A `requires` that no plugin declares as a permission, from core's list of the declared permissions; skipped when core cannot say | warning |
| A `spec.suspend.until` while `enabled` is false, which is ignored | warning |
| A `spec.suspend.until` that has passed: the gate no longer skips its scheduled runs, so remove `spec.suspend` | warning |

The same code reads a Workflow for the form and for these checks, so a problem shown is exactly what the form does otherwise. The catalog reports a kind a selector names that it does not load (a warning, on every kind's selectors). The engine checks the rest, such as the form fields of `spec.steps` and the values a `where` takes, such as a `{values.X}` naming a field the engine's workflow doesn't take.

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
