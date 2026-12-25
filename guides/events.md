# Events

Tools tell kigumi what happened: a service was deployed, a pipeline finished, an incident began. kigumi ties each event to the catalog entity it is about. Then teams react to it, whichever tool sent it:

```
CI, git host, deploy tool ──▶ event-intake ──▶ a Workflow's trigger starts a run
                                          └──▶ an EventSubscription calls another tool
```

| You want to | Use |
|---|---|
| Send an event from a script or CI job | [CDEvents](#from-a-ci-job) with a service account's token |
| Take a tool's own webhook | An [IncomingWebhook](#from-a-tools-own-webhook) |
| Start a workflow on an event | A Workflow's [event trigger](#start-a-workflow) |
| Call another tool on an event | An [EventSubscription](../notify-webhook/README.md#event-subscriptions) and an OutgoingWebhook |
| Start a workflow on a push or pull request | A [repository trigger](../workflows/docs/triggers.md), not an event |

## From a CI job

The job sends a [CDEvent](https://cdevents.dev) as a service account of the team. In GitHub Actions the job's own OIDC token is exchanged for one, so there is no secret to keep ([CI jobs](../auth-token/docs/ci-tokens.md)):

```yaml
permissions: {id-token: write, contents: read}
steps:
  - run: ./deploy.sh production
  - name: Tell kigumi
    env:
      KIGUMI: https://kigumi.example.com
    run: |
      TOKEN=$(kigumi auth exchange --server "$KIGUMI" --github-actions --audience "$KIGUMI" --service-account serviceaccount:default/dev-ci)
      jq -n --arg id "$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT" --arg source "/github/$GITHUB_REPOSITORY" --arg now "$(date -u +%FT%TZ)" '{
        context: {specversion: "0.4.1", id: $id, source: $source, type: "dev.cdevents.service.deployed.0.2.0", timestamp: $now},
        subject: {id: "receipts", type: "service", content: {environment: {id: "production"}, artifactId: "pkg:oci/receipts@1.6.0"}},
        customData: {kigumiEntity: "component:default/receipts"}}' |
      curl -sf "$KIGUMI/api/_cap/cdevents.v1/events" -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' -d @-
```

The account needs `cdevents.event.create` on the entity. Sending the same event (`source`, `id` and type) again within a day is one event, so a job can retry.

## From a tool's own webhook

A tool that can't send CDEvents posts its webhook to an IncomingWebhook. GitHub, for workflow runs that ended:

```yaml
apiVersion: events.kigumi/v1
kind: IncomingWebhook
metadata: {name: github}
spec:
  owner: dev
  serviceAccount: dev-ci
  verify:
    type: hmac
    hmac: {secret: github-hook}
  mappings:
    - when: "headers['x-github-event'] == 'workflow_run' && body.action == 'completed'"
      type: pipelinerun.finished
      id: "headers['x-github-delivery']"
      entity: "'component:default/' + body.repository.name"
      fields:
        name: body.workflow_run.name
        outcome: "body.workflow_run.conclusion == 'success' ? 'success' : 'failure'"
        url: body.workflow_run.html_url
```

In GitHub, add a webhook to `https://kigumi.example.com/api/_cap/cdevents.v1/hooks/default/github` with content type `application/json` and the secret in `<secretsDir>/default/dev/github-hook`, for the event *Workflow runs*. The IncomingWebhook's **Received** tab shows what came and what became of it.

## From Argo Events

A Sensor passes an event on with an HTTP trigger. Post the payload to an IncomingWebhook and leave the filtering and the runs to kigumi, so each rule is in one place:

```yaml
apiVersion: argoproj.io/v1alpha1
kind: Sensor
metadata: {name: to-kigumi}
spec:
  dependencies:
    - {name: deploy, eventSourceName: deploys, eventName: finished}
  triggers:
    - template:
        name: kigumi
        http:
          url: https://kigumi.example.com/api/_cap/cdevents.v1/hooks/default/argo
          method: POST
          headers: {Content-Type: application/json}
          secureHeaders:
            - name: X-Argo-Token
              valueFrom: {secretKeyRef: {name: kigumi-hook, key: token}}
          payload:
            - {src: {dependencyName: deploy, contextKey: id}, dest: id}
            - {src: {dependencyName: deploy, dataKey: body.app}, dest: service}
            - {src: {dependencyName: deploy, dataKey: body.environment}, dest: env}
      atLeastOnce: true                            # without it, Argo Events never tries again
      retryStrategy: {steps: 5, duration: 10s, factor: 2}
      policy: {status: {allow: [200, 202, 204]}}   # retry any other answer
```

The IncomingWebhook checks the token and maps what the Sensor sent:

```yaml
apiVersion: events.kigumi/v1
kind: IncomingWebhook
metadata: {name: argo}
spec:
  owner: dev
  serviceAccount: dev-ci
  verify:
    type: token
    token: {secret: argo-hook, header: X-Argo-Token}
  mappings:
    - type: service.deployed
      id: body.id
      entity: "'component:default/' + body.service"
      fields:
        environment: body.env
```

The `id` is Argo Events' own, so a request it sends twice is one event.

## Start a workflow

```yaml
apiVersion: kigumi/v1
kind: Workflow
metadata: {name: verify-deploy}
spec:
  owner: dev
  engine: workflow-dagu
  workflow: verify-deploy
  targets: [{kinds: [component], types: [service]}]
  triggers:
    - name: after-deploy
      serviceAccount: release-bot
      event: {types: [service.deployed]}
      target: matchedEntities            # the run is for the service deployed
      when: 'trigger.environment == "production"'
      with:
        SERVICE: "{name}"
        ENVIRONMENT: "{trigger.environment}"
```

The run starts as the trigger's service account, which names the plugin that can use it:

```yaml
apiVersion: kigumi/v1
kind: ServiceAccount
metadata: {name: release-bot}
spec:
  owner: dev                           # the Workflow's owner
  assumableBy: [workflows]
```

In `kigumi.yml`, the workflows plugin has `assumeServiceAccounts: true`.

Then grant what each needs. The workflows plugin reads the events, and in a closed catalog the Workflows, accounts and owners. The account sees the entity and its events, and starts and reads the run:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: events-start-workflows}
spec:
  rules:
    - effect: allow
      plugins: [workflows]
      permissions: [cdevents.event.read, catalog.entity.read]
    - effect: allow
      subjects: [serviceaccount:default/release-bot]
      permissions: [catalog.entity.read, cdevents.event.read, workflow.run.start, workflow.run.read]
      resources: {types: [catalog-entity]}
      when: ownerDepth >= 0              # what its own group owns
```

All the fields and reasons are in [Event triggers](../workflows/docs/triggers.md#event-triggers). The demo has the whole chain: see **Verify a deploy** in its [README](../examples/demo/README.md).

## When nothing happens

| Look at | It shows |
|---|---|
| The IncomingWebhook's **Received** tab | Whether the request came, was refused, or matched no mapping |
| The Workflow's **Triggers** tab | What each event the trigger selects decided, and why |
| The Workflow's `TriggersReady` status | An account that can't be used, or can't see the events |
| The workflows plugin's `DeliveryEvents` status | Whether it reads events at all |
