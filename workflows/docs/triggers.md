# Triggers

For people who write Workflows. A trigger starts a Workflow's runs when something changes:

| What changes | Write |
|---|---|
| A push, a pull request or a tag | [`repository`](#start-on-a-push) |
| An image in a registry | [`repository.image`](#image-triggers) |
| A run of another Workflow ends | [`workflowRun`](#chain-workflows) |
| A tool sends an event, such as a deploy | [`event`](#event-triggers) |

An operator turns triggers on once: see [the README](../README.md#triggers). The [Workflow reference](../../../kigumi/docs/catalog-entities/workflow.md#triggers) lists every field. A schedule isn't a trigger here: it stays in the engine.

## Start on a push

This starts a build for each service whose folder a push to `main` changed:

```yaml
spec:
  targets: [{kinds: [component], types: [service]}]
  triggers:
    - name: build-on-main
      serviceAccount: ci-builder          # who the runs start as
      repository:
        ref: acme-platform
        push:
          branches: {include: [main]}
          paths: {include: [services/**], exclude: ["**/*.md"]}
      target: matchedEntities             # one run for each service that changed
      with:
        BRANCH: "{trigger.ref}"
        SERVICE: "{name}"
```

`with` fills in the form's fields, as [templates](../../guides/expressions.md#templates). Without `target: matchedEntities`, one push starts one run.

### The service account

Runs start as the trigger's service account, never as the plugin. The account's team agrees to that by naming the plugin:

```yaml
apiVersion: kigumi/v1
kind: ServiceAccount
metadata: {name: ci-builder}
spec:
  owner: platform                # the Workflow's owner
  assumableBy: [workflows]
```

The account must have the same owner as the Workflow. One team then can't start runs as another team's account.

It also needs these permissions:

| Permission | On | For |
|---|---|---|
| `workflow.run.start` | The Workflow | Every trigger |
| `workflow.run.read` | The entity each run is for, else the Workflow | Every trigger, to see when a run ends |
| `catalog.entity.read` | The Repository, and every entity a run is for | Every trigger |
| `workflow.run.stop` | The entity each run is for, else the Workflow | `concurrency: cancelPrevious` |
| `scm.status.create` | The Repository | [`reportStatus`](#show-the-result-on-the-commit) |
| `workflow.run.read` | The Workflow it follows | [`workflowRun`](#chain-workflows) |
| `cdevents.event.read` | The entity an event is about | [`event`](#event-triggers) |

The engine checks each start as it does for a person, with `context.trigger` set to `repository`. A change freeze on `workflow.run.start` holds these runs back too.

## Choose which changes count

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

- **`labels`:** with `include`, one of the pull request's labels must match. With `exclude`, none may. `labeled` and `unlabeled` are actions, so adding a label can start a run.
- **`when`:** a [CEL](../../guides/expressions.md#conditions-cel) condition that must be true.
- **`debounce`:** waits 5s to 1h after a change. A newer change with the same [key](#when-changes-come-close-together) replaces it, so a burst of pushes starts one run.
- **`rateLimit`:** the most runs the trigger starts in a minute. Default 30. It stops triggers that start each other in a loop. Past it, changes start nothing, and the Workflow's status shows it.

A `when` can use:

| Name | Has |
|---|---|
| `trigger` | `event`, `ref`, `sha`, `actor` and `files`, every file changed |
| `trigger`, for a pull request | Also `number`, `title`, `labels`, `source` and `draft` |
| `trigger`, for `workflowRun` | Also `run`, `workflow` and `status` |
| `trigger`, for `event` | The fields under [Event triggers](#what-a-run-is-told) |
| `entity` | With `matchedEntities` or `event`: the entity the run is for, or the event is about |

Every key is there, even when it is empty. With `entity`, the condition is asked for each entity.

## When changes come close together

`concurrency` decides what happens when a change comes while a run for an older change is still going:

| `policy` | What happens |
|---|---|
| `queue` (default) | The newer run waits for the older one to end. Of several waiting, only the newest runs. |
| `cancelPrevious` | The older run is stopped, and the newer one starts. If the engine can't stop it, the newer one waits. |
| `allow` | Both run. |

This is for each `key`:

| `key` | Runs that wait for each other |
|---|---|
| `ref` (default) | The same branch, tag or pull request number |
| `entity` | The same entity |
| `ref+entity` | Both the same |

For an image, `ref` is the tag. For an event, it is the entity with the event's type, environment and name.

Runs that one change starts for several entities never wait for each other. At most 200 changes and 200 runs wait for a trigger.

A run that waited is checked again before it starts: its trigger, account and owner, whether the workflow is paused or suspended, and what the account can see.

## Show the result on the commit

```yaml
      reportStatus: {enabled: true}
```

The commit then shows the run on the git host, as a check on the pull request. It is `pending` when the run starts, then `success`, `failure` or `error`. It links to the Workflow in kigumi.

The check is named `kigumi/<trigger>`. Set `context` for another name. A status that can't be reported is logged and counted, and never fails the run.

## Pull requests from forks

A pull request from a fork runs code that nobody in the team has reviewed. `pullRequest.forks` decides:

- **`ignore`** (default): it starts nothing.
- **`approve`:** it waits until someone reads the change and approves it. They need `workflows.fork-pull-request.start` on the Workflow.

Approve on the Workflow's **Triggers** tab, or from a terminal:

```sh
kigumi workflow triggers default/build-service          # what waits, with ids, then the latest decisions
kigumi workflow approve default/build-service <id> --reason "Read the change"
kigumi workflow refuse default/build-service <id> --reason "Unknown author"
```

Or through the API:

```sh
curl -H "Authorization: Bearer $KIGUMI_API_TOKEN" \
  "$KIGUMI_SERVER/api/workflows/workflows/default/build-service/triggers/approvals"
curl -X POST -H "Authorization: Bearer $KIGUMI_API_TOKEN" -H "Content-Type: application/json" \
  -d '{"approve": true, "reason": "Read the change"}' \
  "$KIGUMI_SERVER/api/workflows/workflows/default/build-service/triggers/approvals/<id>"
```

- **An approval is for the commit that was read.** A newer commit replaces the waiting approval, and needs its own.
- **It doesn't expire.** It goes when the pull request is closed or merged, or when the Workflow or trigger is removed. At most 500 wait; past that, the oldest is dropped.
- **Approved runs start as the trigger's service account,** as they would without the wait.
- **The audit trail comes first.** It records `workflows.fork_pull_request.approve` or `workflows.fork_pull_request.deny`, with the pull request, the commit and the git login of who pushed it. If the trail can't take it, nothing starts and the approval still waits.

kigumi can't tell which kigumi user pushed a commit. Give `workflows.fork-pull-request.start` only to reviewers.

## Image triggers

Start runs when an image is pushed. The image is a `Repository` of `type: oci`:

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

A run gets `{trigger.image}` (the `oci://` URL), `{trigger.tag}`, `{trigger.digest}` and `{trigger.registry}`.

- **Deploy by the digest.** A tag that is pushed again can point somewhere else. Docker Hub and Quay send no digest, so resolve the tag in the run first.
- It needs `repository.ref`, and starts one run.
- It can't be combined with `push`, `pullRequest`, `tag` or `target: matchedEntities`.

## Chain Workflows

Start a run when a run of another Workflow ends, such as a deploy after a build:

```yaml
    - name: deploy-after-build
      serviceAccount: ci-deployer
      workflowRun:
        workflow: build-service
        statuses: [succeeded]           # the default
      with:
        BUILD_RUN: "{trigger.run}"
```

`with` can use `{trigger.run}`, `{trigger.workflow}` and `{trigger.status}`.

If runs ended while the plugin was away, it catches up from the followed Workflow's 20 newest runs. Runs that ended before the trigger existed start nothing.

To have someone approve the deploy, add an approval step to the engine's workflow. The run starts and waits there: see [Runs waiting for approval](../README.md#runs-waiting-for-approval).

## Event triggers

Start runs when a tool sends an event about an entity, whichever tool it is. The [event-intake plugin](../../event-intake/README.md) takes them in. The [Events guide](../../guides/events.md#start-a-workflow) has a full example with its policy.

```yaml
triggers:
  - name: verify-after-deploy
    serviceAccount: ci-deployer
    event:
      types: [service.deployed]
      entities: {kinds: [component], owners: [group:default/payments]}
    when: 'trigger.environment == "production"'
    with:
      SERVICE: "{trigger.entity}"
      VERSION: "{trigger.artifactId}"
```

The types are `pipelinerun.finished`, `taskrun.finished`, `change.merged`, `artifact.published`, `service.deployed`, `testsuiterun.finished`, `incident.detected` and `incident.resolved`.

### Which entities

`entities` is an [entity selector](../../../kigumi/docs/catalog-entities/selectors.md). `me` and `my-groups` select nothing here.

To start each run for the entity, so it shows on the entity's page, use the Workflow's `targets`:

```yaml
targets: [{kinds: [component], types: [service]}]
triggers:
  - name: gather-logs
    serviceAccount: ci-support
    event: {types: [incident.detected]}
    target: matchedEntities
```

With both, an entity must match both. The account must be able to read the entity and hold `cdevents.event.read` on it, or the event starts nothing.

### What a run is told

`with` and `when` have these in `trigger`. One the event doesn't have is empty.

| Field | Holds |
|---|---|
| `event`, `eventId` | The type and the event's id |
| `entity` | The entity it is about |
| `outcome`, `name`, `environment`, `artifactId` | What the tool sent |
| `url`, `repositoryUrl`, `description` | What the tool sent |
| `data` | The whole event, such as `trigger.data.subject.content`. In `when` and `KIGUMI_TRIGGER` only. |

A `service.deployed` event usually has no `outcome`: it means the deploy succeeded. Templates such as `{name}`, and `entity` in `when`, are the entity the event is about.

**Treat the text as untrusted.** A tool can send anything. In a script, use it as a quoted variable, `"${ENVIRONMENT}"`, never inside `eval` or an unquoted command.

### Rules for event triggers

- An event sent twice with the same id starts one run.
- A deploy to staging never replaces a waiting one to production, as the default key has the environment.
- A Workflow that deploys, with a trigger for deployments, starts itself again. Narrow it with `when`. `rateLimit` stops the loop if you don't.
- `reportStatus` isn't for these: there is no commit.

## Pause a trigger

Pause the workflow in its engine. Its triggers then start nothing, with the reason `Paused`, and the Triggers tab shows it. The Workflow's [`spec.suspend`](run-gate.md#suspend-a-schedule) stops them too.

To stop one trigger for good, remove it from the Workflow.

## Why a change started nothing

Open the Workflow's **Triggers** tab. It lists what each change led to, with a reason. `kigumi workflow triggers <namespace>/<name>` shows the same, and so does the API:

```sh
curl -H "Authorization: Bearer $KIGUMI_API_TOKEN" \
  "$KIGUMI_SERVER/api/workflows/workflows/default/build-service/triggers/activity?limit=20"
```

| Parameter | Meaning |
|---|---|
| `limit` | 1 to 200. Default 50. |
| `result` | `started`, `waiting`, `failed` or `skipped`. Can be repeated. |
| `trigger` | Only this trigger's, by name. |
| `cursor` | The `nextCursor` of the answer before, for the next page. |

Anyone who can read the Workflow sees its decisions, newest first. They are kept for 7 days, at most 50,000 in all.

A decision has the trigger, the change, the entity, the result and the reason. The change is the branch or tag, commit, pull request and git login; or the image's URL, tag and digest. An event's entity, outcome and environment show only to people who can read the entity and hold `cdevents.event.read` on it.

The last failed decision of a trigger also shows on the Workflow's catalog page, as the condition `TriggersReady`. It goes when the trigger next starts a run.

<!-- reasons: tied to reasons in triggers.go -->
| Reason | Result | Meaning |
|---|---|---|
| `Started` | started | The run started, or had already |
| `NotListening` | skipped | The trigger takes no change of this kind (counted, not kept) |
| `Deleted` | skipped | The branch or tag was deleted |
| `Branch` | skipped | `branches` leaves the branch out |
| `Tag` | skipped | `tags` leaves the tag out |
| `Action` | skipped | `actions` leaves this pull request action out |
| `Labels` | skipped | The pull request's labels don't match `labels` |
| `Draft` | skipped | A draft pull request, with `drafts: skip` |
| `Fork` | skipped | A pull request from a fork, with `forks: ignore` |
| `ForkNeedsApproval` | waiting | It waits for [someone to approve it](#pull-requests-from-forks) |
| `ApprovalRefused` | skipped | Someone refused the runs |
| `SkipMarker` | skipped | The newest commit's message has one of the `skipMarkers` |
| `Paths` | skipped | No changed file matches `paths` |
| `UnknownPaths` | skipped | The changed files aren't known in full, with `onUnknownPaths: skip` |
| `Condition` | skipped | `when` is false |
| `ConditionFailed` | failed | `when` couldn't be worked out, such as for a field the entity doesn't have |
| `RunStatus` | skipped | The run it follows ended in a status that `statuses` leaves out |
| `Entities` | skipped | The trigger doesn't select the entity the event is about (counted, not kept) |
| `EntityNotReadable` | skipped | The account can't read the entity the event is about (counted, not kept) |
| `EventNotReadable` | failed | The account lacks `cdevents.event.read` on an entity the trigger selects (counted, and shown on the Workflow without the event) |
| `NoEntities` | skipped | With `matchedEntities`, no entity the Workflow targets holds a changed file |
| `FanOut` | failed | More entities than `fanOut.max` (default 20), so no runs started |
| `Paused` | skipped | The workflow is paused in the engine |
| `Suspended` | skipped | The Workflow's `spec.suspend` holds |
| `Debounced` | waiting | It waits its `debounce` for newer changes |
| `Queued` | waiting | A run with the same key, for an older change, is still going |
| `Superseded` | skipped | A newer change came while it waited |
| `Withdrawn` | skipped | The pull request was closed or merged while it waited, or wasn't from a fork |
| `RateLimited` | failed | The trigger reached its `rateLimit`, or 200 of its runs wait already |
| `AccountNotAllowed` | failed | The account doesn't exist, can't be used (`assumableBy`, `assumeServiceAccounts`), or has another owner than the Workflow |
| `RepositoryNotReadable` | failed | The account can't read the Repository |
| `Denied` | failed | The engine refused the run, such as for `workflow.run.start` or a value in `with` |
| `StartFailed` | failed | The engine, the catalog or core couldn't be reached for two minutes |
| `WorkflowNotReady` | failed | The engine has no such workflow, or can't show it to the account |
<!-- /reasons -->

## What you can rely on

- **A change starts its run once,** even when it is read twice. The run's id is made from the change, the Workflow, the trigger and the entity.
- **A restart loses nothing.** What waits is saved in the plugin's database, together with how far the changes were read.
- **Changes while the plugin was down still count,** as long as the plugin that heard them keeps them: a day for the scm plugin. After a longer gap, triggers go on from the present, and `workflows_trigger_events_missed_total` goes up.
- **An outage is retried** for about two minutes. Then the decision is `StartFailed`. A trigger's later changes wait behind it, so they stay in order. Other triggers go on.
- **The first start ignores the past.** Changes from before the plugin first started start nothing.
- **Events only wake the plugin.** It reads the changes, and the runs it follows, every 30 seconds anyway.
