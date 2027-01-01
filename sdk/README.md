# Go SDK

The SDK does the work every plugin has in common: listening, health, logs, sign-in and calls to core. It is optional. Plugins talk plain HTTP, and the SDK only wraps that.

New to plugins? Start with [Writing a plugin](../../kigumi/docs/plugin-development.md), which explains the rules. These pages explain the Go code.

## Use it

In your plugin's module:

```sh
go get kigumi.sadman.xyz/kigumi-plugins/sdk/go@latest
```

The plugins in this repository take it from the folder next to them instead, with a `replace` line in their `go.mod`.

[`notify-email/main.go`](../notify-email/main.go) is a good `main` to copy. It sets up the token, logs, traces, the address and the health check.

## Find a package

**[Run a plugin](docs/running.md)**

| Package | What it does |
|---|---|
| [`listener`](docs/running.md#listener) | Serves on the address you are given, and answers container health checks. |
| [`buildinfo`](docs/running.md#buildinfo) | Tells which version of the plugin runs. |
| [`memlimit`](docs/running.md#memlimit) | Keeps the plugin to its container's memory limit. |
| [`store`](docs/running.md#store) | Keeps records in SQLite or PostgreSQL. |
| [`shortlived`](docs/running.md#shortlived) | Shares sign-ins under way, limits and used tokens between replicas of your plugin. |
| [`envfile`](docs/running.md#envfile) | Reads the token from a mounted file. |
| [`health`](docs/running.md#health) | Answers core's health check, with conditions for admins. |
| [`core`](docs/running.md#core) | Calls core and other plugins, and tells "down" from "not there". |
| [`logs`](docs/running.md#logs) | Logs so that core can read it, and passes request ids and traces on. |
| [`tracing`](docs/running.md#tracing) | Sends the plugin's own spans. |
| [`metrics`](docs/running.md#metrics) | Serves Prometheus metrics. |
| [`coretest`](docs/running.md#coretest) | Tests what the plugin does while another one is down. |
| [`route`](docs/running.md#route) | Names the route of each request for core's metrics. |

**[People and secrets](docs/security.md)**

| Package | What it does |
|---|---|
| [`identity`](docs/security.md#identity) | Checks who a request is from. |
| [`authz`](docs/security.md#authz) | Asks whether someone has a permission. |
| [`permissions`](docs/security.md#permissions) | Holds the names of the contracts' permissions. |
| [`serviceaccount`](docs/security.md#serviceaccount) | Calls other plugins as a service account. |
| [`audit`](docs/security.md#audit) | Records what the plugin did in the audit trail. |
| [`credential`](docs/security.md#credential) | Describes a credential in the plugin's config. |
| [`teamsecret`](docs/security.md#teamsecret) | Reads the secrets that teams name in their entities. |
| [`secretstore`](docs/security.md#secretstore) | Connects a secret backend, such as Vault, without reading a value. |
| [`oidc`](docs/security.md#oidc) | Checks signed tokens from an identity provider. |

**[The catalog](docs/catalog.md)**

| Package | What it does |
|---|---|
| [`catalog`](docs/catalog.md#catalog) | Reads entities, hears their changes and reports status on them, the same from every replica (`catalog/observed`). |
| [`entitymatch`](docs/catalog.md#entitymatch) | Selects entities by kind, owner, labels and more. |
| [`entitytemplate`](docs/catalog.md#entitytemplate) | Fills templates such as `{namespace}/{name}`. |
| [`celx`](docs/catalog.md#celx) | Adds the CEL functions that kigumi's expressions share. |
| [`glob`](docs/catalog.md#glob) | Matches patterns such as `*-prod`. |

**[Events and background work](docs/events.md)**

| Package | What it does |
|---|---|
| [`events`](docs/events.md#events) | Publishes events, and watches others'. |
| [`controller`](docs/events.md#controller) | Handles each changed thing by its key, and tries again when that fails. |
| [`eventlog`](docs/events.md#eventlog) | Keeps events in your store until core has them. |
| [`spool`](docs/events.md#spool) | Keeps webhooks in your store until you have handled them. |

**[Provide a capability or a page](docs/providing.md)**

| Package | What it does |
|---|---|
| [`picker`](docs/providing.md#picker) | Suggests values for form fields. |
| [`facts`](docs/providing.md#facts) | Offers facts about entities, such as for scorecards. |
| [`software`](docs/providing.md#software) | Tells what software images and services contain. |
| [`sbom`](docs/providing.md#sbom) | Reads SBOMs. |
| [`findings`](docs/providing.md#findings) | Tells which security problems a tool found. |
| [`scanfile`](docs/providing.md#scanfile) | Reads the files of security scanners. |
| [`imageref`](docs/providing.md#imageref) | Reads the names of images. |
| [`running`](docs/providing.md#running) | Finds which images each service runs. |
| [`toolprojects`](docs/providing.md#toolprojects) | Connects entities to the projects of a tool, and reads those. |
| [`download`](docs/providing.md#download) | Reads a public list when it changed. |
| [`workflowsecrets`](docs/providing.md#workflowsecrets) | Finds where the secrets a Workflow names are kept, for its runs. |
| [`workflowfields`](docs/providing.md#workflowfields) | Reads and checks a Workflow's entity and picker fields. |
| [`workflowruns`](docs/providing.md#workflowruns) | Holds what every workflow engine does alike. |
| [`notifychannel`](docs/providing.md#notifychannel) | Counts a channel's deliveries, and sends each one once (`notifychannel/sent`). |
| [`auditsink`](docs/providing.md#auditsink) | Runs a plugin that copies the audit log elsewhere. |
| [`editurl`](docs/providing.md#editurl) | Builds links to edit a source's files. |
| [`pager`](docs/providing.md#pager) | Draws the pager on a page made on the server. |
| [`timezone`](docs/providing.md#timezone) | Writes times for people. |

To test your plugin against the contracts, use `plugintest`. It is part of core's `spec` module: see [Testing](../../kigumi/docs/plugins/testing.md).

## The SDK's metrics

Some SDK packages have metrics of their own. [`metrics`](docs/running.md#metrics) serves them with your plugin's.

They have the same names in every plugin, without a prefix. One query then covers all plugins, and core's `plugin` label tells them apart. Many follow the names Kubernetes and OpenTelemetry use, so their dashboards work.

Your plugin's README doesn't list these.

| Metric | Type | Labels | What |
|---|---|---|---|
| `http_client_request_duration_seconds` | histogram | `http_request_method`, `server_address`, `server_port`, `http_response_status_code`, `error_type` | Time to the response's headers, for each call through `logs.Transport`. |
| `informer_lists_total` | counter | `informer`, `reason` (`start`, `gone`, `resync`), `result` (`success`, `error`) | Lists of the owner's state: the first, after a watch's position was gone, or the regular one. |
| `informer_events_total` | counter | `informer` | Events heard and handed on. |
| `informer_watching` | gauge | `informer` | 1 while the watch is open. |
| `informer_last_sync_timestamp_seconds` | gauge | `informer` | When it last listed, in Unix seconds. |
| `controller_reconcile_total` | counter | `controller`, `result` (`success`, `requeue`, `error`) | Reconciles. `error` includes panics. |
| `controller_reconcile_panics_total` | counter | `controller` | Reconciles that panicked. |
| `controller_reconcile_duration_seconds` | histogram | `controller` | How long a reconcile takes. |
| `workqueue_depth` | gauge | `name` | Keys waiting now, not those due later. |
| `workqueue_adds_total` | counter | `name` | Keys queued. |
| `workqueue_retries_total` | counter | `name` | Keys queued again after a failure. |
| `workqueue_queue_duration_seconds` | histogram | `name` | How long a key waits for a worker. |
| `store_up` | gauge | | 1 while the plugin's database can be used, 0 while it can't or the plugin has none. |
| `store_schema_version` | gauge | | The number of the last schema change in the plugin's database. |
| `store_lease_held` | gauge | `lease` | 1 while this replica does the job only one replica does at a time, else 0. |
| `store_operation_duration_seconds` | histogram | `operation` | How long a call to the database takes, with the wait for a connection. `operation` is `query`, `exec` or `tx`. |
| `store_operation_failures_total` | counter | `operation` | Calls to the database that failed. |
| `tracing_spans_exported_total` | counter | | Spans sent to the collector. |
| `tracing_spans_failed_total` | counter | | Spans the collector didn't take, and so lost. |
| `workflow_runs_started_total` | counter | `trigger` (`manual`, `schedule`, `retry`, `rerun`, `api`, `repository`, `other`) | Runs a workflow engine started. |
| `workflow_runs_finished_total` | counter | `result` (`succeeded`, `failed`, `cancelled`, `skipped`) | Runs that finished. A gate or precondition kept a `skipped` run from starting. |
| `workflow_run_duration_seconds` | histogram | `result` | How long a finished run took, up to a day. Skipped runs aren't timed. |
| `workflow_runs_active` | gauge | `status` (`queued`, `waiting`, `running`) | Runs not finished now. |
| `notify_channel_deliveries_total` | counter | `result` (`sent`, `duplicate`, `rate_limited`, `retry`, `rejected`) | Deliveries a notification channel was asked to make. |
| `notify_channel_send_duration_seconds` | histogram | `result` (`sent`, `rate_limited`, `retry`, `rejected`) | How long sending takes, to the mail server, webhook or other end. |

### Labels

`http_client_request_duration_seconds` is OpenTelemetry's `http.client.request.duration`, with its labels:

- **`http_request_method`, `server_address`, `server_port`:** what was called. Never the path.
- **`http_response_status_code`:** the answer's status.
- **`error_type`:** for an answer of 400 and up, the status. For no answer, `timeout`, `canceled`, `dns`, `connection` or `_OTHER`.

The other labels:

- **`informer`** is `InformerOptions.Name`. It is `catalog` for the catalog's `Watcher`.
- **`controller`** and the queue's **`name`** are the name you give `controller.New`.
- **`notify_channel_*`:** notifications tries a `retry` or `rate_limited` delivery again. It never tries a `rejected` one again.
- **`workflow_*`:** only engines serve these. They have no label for the Workflow, since that would make series for each one. The engine shows a Workflow's own runs.
