# kigumi demo

Every first-party plugin running together on your machine: single sign-on, passwords and guest access, a software catalog from files and git, role-based access, self-service workflows with live runs, and documentation.

## Run it

You need Go, git and curl, with kigumi and this repository checked out side by side (`kigumi/` and `kigumi-plugins/`). In either repository:

```sh
make demo
```

It builds core and runs [`run.sh`](run.sh). To use a kigumi binary you built elsewhere, set `KIGUMI=/path/to/kigumi`.

The first run builds the plugins and Dex and downloads Dagu and gomplate, so it takes a few minutes. Later runs start in seconds.

Open **http://127.0.0.1:8080**.

## Users

Sign in on the sign-in page with any of these:

| User | Password | Signs in with | Group | Can |
|---|---|---|---|---|
| `alice` | `alicepass` | Username and password | admins | Everything, including the Permissions page and restricted components |
| `bob` | `bobpass1` | Username and password | dev | What dev owns, the directory and what is shared; the rest of the catalog only found (Limited). The problems of what he reads, start and stop workflows |
| `carol@example.com` | `carolpass` | Sign in with Dex (single sign-on) | dev | Same as bob |
| Guest | none | Continue as guest | guest | Home, and kigumi's own docs and API docs |

Groups come from the catalog (`admins` and `dev` sit under `engineering`), so this is also what each person's profile shows.

### API tokens

Signed in, open **API tokens** in **Settings** (user menu) to make a token, then call the API as yourself:

```sh
curl -H "Authorization: Bearer kgm_..." http://127.0.0.1:8080/_kigumi/me
```

alice also sees everyone's tokens under **Administration** in the user menu.

### Dagu

The demo's workflow engine has its own UI, outside kigumi:

| URL | User | Password |
|---|---|---|
| http://127.0.0.1:8090 | `admin` | `adminpass` |

You don't need it for the demo. kigumi shows runs and logs itself.

## What to try

**Catalog** (`/catalog`)

- Filter and search entities, then open `receipts` and its **Relations** graph.
- Open its **Instances** tab: `receipts` is one component, run in production and development, an Instance in each. Compare `receipts-prod` (red, production) with `receipts-dev` (green, dev): pages are coloured by environment. An instance takes its owner from its component (marked **default**, with where it came from), and names what it depends on in its environment, `receipts-db-prod` or `receipts-db-dev`.
- Open `payments-api` for interactive API docs on the **Definition** tab.
- Sign in as alice, then bob: the catalog is closed by default. Bob reads what dev owns, the people and teams, `payments-api` (shared with everyone through `metadata.access`) and the holidays; `ledger` and `ledger-api`, owned by admins, he only finds: marked Limited, with their owner and nothing else. The admins group itself he doesn't see.
- Defaults fill in what entity files leave out: the platform's DefaultRule in [`git-catalog/defaults.yaml`](git-catalog/defaults.yaml) gives each service, resource and API a `team` label from its owner. On `receipts`, the label is marked **default**, with the rule it came from; the **Source** tab still shows the file as written.

**Workflows** (`/workflows`)

- Run **Create a service**. The run renders [`templates/service`](templates/service) with [gomplate](https://docs.gomplate.ca) into a git repository of its own in `data/services/<name>`, and the new service shows up in the catalog within a few seconds, with who created it and with which workflow on its **Metadata** card. kigumi hands the run the form's values; any template tool would do.
- On `receipts-dev`, an instance of receipts, open the **Workflows** tab and run **Restart a service**: a service is restarted where it runs. Service and environment are filled in from the instance, and **View the run** takes you to its **Runs** tab.
- Open **Restart a service** from the Workflows page, as `bob` (developers) and as `alice` (admin), and open its Environment picker: both may read all three Environments, but Production is listed greyed out for bob, "You may not use this here", because developers may use every Environment but production for that field (`requires: workflows.field.use`, `policies/workflows.yaml`). Starting a run with it is refused all the same.
- As alice, open **Restart a team's service** from the Workflows page (it is owned by admins, so bob does not see it). Service waits for Team ("Choose Team first"); pick `dev` and it offers only the instances dev owns. Pick a service, then change the team to `admins`: the service is removed from the form, and the page says so. The Workflow's `where` (`owners: ["{values.TEAM}"]`) is what makes Service depend on Team; workflow-dagu fills it in again when the run starts and when it is retried, so a service the team does not own is refused all the same.
- On `receipts`, open the **Workflows** tab and run **Add a cache**: Regions and Size are picker fields of `picker-static`'s lists (`kigumi.yml`). Regions is the named picker `region`; Hyderabad is listed but can't be picked ("Full until March"). Size offers the sizes for receipts' lifecycle, production, and Large only to admins: as `bob` it isn't there, and starting with it typed in is refused, as the engine asks the picker about each value.
- Open a run to see its graph, timeline and logs, live while it runs.
- **Back up receipts** asks kigumi's run gate before each scheduled run ([`dagu/receipts-backup.yaml`](dagu/receipts-backup.yaml)), as the `workflow-gate` service account ([`policies/workflow-gate.yaml`](policies/workflow-gate.yaml)). The token is in `data/gate-token`: the smoke test makes one, or, as bob, make one under **API tokens**, **Service account tokens**, for `workflow-gate`, and save it there; without it the backups go on (`--on-error allow`). Its catalog page's **Admitted** condition says what the gate last answered. A policy denying `workflow.run.start` would skip them; the year-end `change-freeze` does not, as a backup names no production entity or `environment` label.
- **Report receipts** is suspended in [`git-catalog/workflows.yaml`](git-catalog/workflows.yaml) (`spec.suspend`): its page says why, the gate skips the runs Dagu's schedule starts, and you may still start it. Start one in Dagu's own UI instead, and the gate skips it too (the gate account may start only what its schedule starts); the run shows as skipped.

**Repositories and triggers**

forge (`tools/forge`) stands in for a git host and an image registry: the acme/platform monorepo, as GitHub Enterprise answers at `https://127.0.0.1:8097/api/v3`, and receipts' image at `oci://127.0.0.1:8097/acme/receipts`. It sends scm and registry their signed webhooks. Change things with its own endpoints:

```sh
F="curl -sS --cacert data/forge/cert.pem https://127.0.0.1:8097/-"
$F/push -d '{"branch": "main", "files": ["services/receipts/main.go"], "message": "Faster lookups"}'
$F/pull -d '{"source": "receipts-export", "title": "Export receipts as CSV", "files": ["services/receipts/export.go"], "author": "carol"}'
$F/image -d '{"repository": "acme/receipts", "tag": "v1.6.0"}'
$F/statuses   # the checks kigumi reported on commits
```

- A push to main that changes `services/receipts/` runs **Build a service** for receipts only; a change to a Markdown file builds nothing (`build-on-main` in [`git-catalog/workflows.yaml`](git-catalog/workflows.yaml)).
- A pull request runs its check (`check-pull-requests`): the commit gets `kigumi/build` pending, then success or failure.
- An image tagged `v1.6.0` deploys receipts to development (`deploy-release`); `v1.7.0-rc.1` starts a deploy that waits at its `review` step for approval in Dagu (`deploy-candidate`). Its plan, and a ticket to give, show on the run in **Runs** of receipts-dev, whose badge counts what waits for you; dev hears of it under the bell. Alice or bob approves or rejects it there, but no one approves a run they started themselves (policy `four-eyes`). `latest` deploys nothing.
- A deploy starts **Verify a deploy** (`after-deploy`), whichever tool made it. dev's CI tells kigumi with its own webhook, which the `dev-ci` IncomingWebhook makes an event of ([`git-catalog/event-intake.yaml`](git-catalog/event-intake.yaml)):

  ```sh
  curl -sS http://127.0.0.1:8080/api/_cap/cdevents.v1/hooks/default/dev-ci \
    -H "X-Ci-Token: $(cat data/event-intake-secrets/default/dev/dev-ci-hook)" -H 'Content-Type: application/json' \
    -d '{"kind": "deploy", "id": "deploy-1", "service": "receipts", "env": "development"}'
  ```

  Send it again with the same `id` and nothing more starts. The webhook's **Received** tab shows both.
- The runs are `release-bot`'s, a service account dev owns that the workflows plugin may act as ([`policies/triggers.yaml`](policies/triggers.yaml)). Each Workflow's **Triggers** tab shows what each change started, and why the others started nothing.
- Open `acme-platform` in the catalog: its **Pull requests** and **Branches** tabs list forge's. On `receipts`, **Pull requests** shows only those that change its folder. As bob, `platform-gitops` (owned by admins) isn't there.

**Docs** (`/docs`)

- kigumi's own docs are featured first: these repositories' READMEs and `docs/` folders, read as they are.
- Search every doc from the Docs page, or one doc from its sidebar: try `restarting`, or a typo such as `databse`.
- Open `receipts` in the catalog, then its **Docs** tab: the receipts runbook, from [`handbook/`](handbook).
- In the runbook, links to entities go to the catalog, and the diagram is a file next to the page.
- Diagrams from text: **Restart the service** has a Mermaid flowchart, drawn in your browser; **Database space** a D2 diagram, drawn on the server by `diagram-d2`, which the **Docs** tab shows too; the payments guide's **Webhooks** a Mermaid sequence. Switch between light and dark: they follow.
- Open `payments-api`, then **Docs**: the Payments API guide, a TechDocs-style site (`mkdocs.yml`) read from a git repository over HTTP, from [`git-docs/`](git-docs).

**Access**

- As alice, open **Permissions** to see roles, bindings and policies. Bob doesn't have this page.
- Core's Prometheus metrics are at http://127.0.0.1:9100/metrics (`telemetry.metrics.listen`), not on :8080, so only who reaches that address reads them.
- `make monitoring`, with podman or docker on Linux, starts an OpenTelemetry Collector on 127.0.0.1:4320, Prometheus at http://127.0.0.1:9090 with kigumi's alert and SLO rules, and Grafana at http://127.0.0.1:3000 on kigumi's dashboard, read-only and without signing in. It runs push mode, as [production can](../../../kigumi/docs/observability.md): core pushes its metrics over OTLP every 10 seconds, tracesink forwards them to the collector, and the collector writes them to Prometheus's OTLP receiver, under the names the scrape at :9100 serves. Nothing scrapes. The rules and dashboard come from core's `monitoring` folder, copied afresh at each start; `make monitoring-stop` ends all three. `PROMETHEUS_PORT` and `GRAFANA_PORT` move them.

  ```mermaid
  flowchart LR
    browser["Browser pages"] -- "OTLP: vitals, errors, spans" --> core["kigumi core<br/>counts kigumi_browser_*"]
    plugins["Plugins"] -- "OTLP: their own spans" --> sink
    core -- "OTLP: spans, logs, metrics" --> sink["tracesink :4318<br/>keeps spans and logs for smoke"]
    sink -- "OTLP, with make monitoring" --> otel["OpenTelemetry Collector :4320<br/>stores nothing"]
    otel -- "OTLP: metrics" --> prom["Prometheus :9090<br/>stores, runs the rules"]
    otel -. "spans, logs" .-> stores["Tempo, Loki<br/>in production, not in the demo"]
    prom --> grafana["Grafana :3000"]
  ```

- Every page sends browser telemetry (`telemetry.browser`, spans of every page load in the demo) to core, which counts it as `kigumi_browser_*` (the dashboard's Browser row) and passes it to tracesink: `curl -s 127.0.0.1:4318/spans | grep kigumi-browser` shows a page's spans, its calls in the same trace as core's.
- Core's log is on the terminal as text and in `data/logs/kigumi.log` as JSON, plugins' lines included; each request's access line is in `data/logs/access.log`. Both rotate at 10 MB.
- Policies are in [`policies/`](policies) and in the catalog under `kigumi-system`. Edit one, and the change applies within about 10 seconds. Put your own in `data/policies/`, which git ignores: the smoke test briefly freezes two workflows there for all but admins, to check the break glass.

**Notifications** (the bell, and **Notifications** in **Settings**)

- Plugins notify people and teams, such as auth-token when an API token expires soon or is reported leaked.
- Run a workflow and you hear how it ended. **Back up receipts** also runs on Dagu's schedule every five minutes and fails about one run in three: dev hears of each failure, and of the next success as "works again".
- Under **Settings**, choose per topic whether it reaches your inbox and your email, and see how your teams' notifications are routed.
- Each notification goes to the inbox and by email: to a team's mailbox (`dev@example.com`) and to a person's own address for what names them. The emails go to mailsink, a stand-in mail server that sends nothing on.
- Schedules are code: [`git-catalog/schedules.yaml`](git-catalog/schedules.yaml) has dev's business hours and a database maintenance window. `jp-holidays`, Japan's public holidays from last year to two years ahead, is worked out by [`tools/jpholidays`](tools/jpholidays/main.go) each time `run.sh` runs, so the demo never runs out of dates (kigumi ships no holiday data). They are `Schedule` entities that plugins read by ref.
- Team routing is code: dev's webhooks and its NotificationPolicy are catalog entities in [`git-catalog/notify-routing.yaml`](git-catalog/notify-routing.yaml). Warnings go to dev's mailbox (`dev@example.com`) and its pager, workflow failures and recoveries to its chat in business hours; on Japanese public holidays (`jp-holidays`) everything but danger is muted; both webhooks are hooksink, which checks each signature and logs to `data/hooksink.log`. **Deliveries → Details** shows the request and the route that sent it. Edit the file and run `./run.sh` again to change it.
- **Silences** hold back what matches, for a while; **Silence** on a notification fills one in. As alice, **Deliveries** shows each email, what it said and how it went.

**Audit trail**

- Core records who did what in `data/audit`, hash-chained and signed. `kigumi audit verify data/audit` checks it.
- Three sinks keep a copy elsewhere, as `audit.sinks` in `kigumi.yml` says. auditstore stands in for the places they write, under `data/auditstore`:
  - audit-sink-http posts JSON lines, as to a log service: `http.jsonl`.
  - audit-sink-syslog sends RFC 5424 messages, as to a syslog server: `syslog.log`.
  - audit-sink-s3 puts objects locked in compliance mode, as in a bucket with Object Lock: `s3/kigumi-audit/<instance>/`, each object's lock in a `.lock` file beside it, and the checkpoint keys in `keys/`.

**APIs** (`/api-docs`)

- Browse kigumi's own APIs and send requests as the signed-in user.

## Services and ports

| Service | Address |
|---|---|
| kigumi | http://127.0.0.1:8080 |
| Dex (sign-in provider) | http://127.0.0.1:5556 |
| Dagu (workflow engine) | http://127.0.0.1:8090 |
| githttp (git repositories for docs) | http://127.0.0.1:8091 |
| mailsink (stand-in mail server for notify-email) | SMTP on 127.0.0.1:1025 |
| hooksink (stand-in webhook receiver for notify-webhook) | HTTP on 127.0.0.1:8092; logs to `data/hooksink.log` |
| tracesink (stand-in OpenTelemetry collector for core's spans, logs and metrics) | OTLP/HTTP on 127.0.0.1:4318; a trace's spans at http://127.0.0.1:4318/spans?trace=<trace id>, which every log line names as `trace_id`. Forwards to `make monitoring`'s collector on 127.0.0.1:4320 while that runs |
| ciissuer (stand-in CI platform's OpenID Connect issuer, as GitHub Actions') | http://127.0.0.1:8093; signs a job's ID token at `/token`, as below |
| auditstore (stand-in log service, syslog server and S3 bucket for the audit sinks) | JSON lines on http://127.0.0.1:8094/audit, syslog on TCP 127.0.0.1:8095, S3 on http://127.0.0.1:8096; writes to `data/auditstore` |
| forge (stand-in git host and image registry for scm and registry) | https://127.0.0.1:8097, its certificate in `data/forge/cert.pem`; GitHub's API at `/api/v3` |

Dex, Dagu, githttp and mailsink start and stop with the demo.

A CI job acting as the `deploy-bot` service account, with no stored secret: ciissuer signs it an ID token as GitHub Actions would, kigumi checks it against `deploy-bot`'s trust rule (`spec.federation` in `catalog-source-fs/examples/catalog/org.yaml`: acme/payments' main branch and `v*` tags) and gives a token that lasts 30 minutes. It shows under API tokens, Service account tokens, as exchanged by demo-ci.

```sh
export ACTIONS_ID_TOKEN_REQUEST_URL=http://127.0.0.1:8093/token ACTIONS_ID_TOKEN_REQUEST_TOKEN=$(cat data/ci-request-token)
export KIGUMI_API_TOKEN=$(kigumi auth exchange --server http://127.0.0.1:8080 --github-actions --audience http://127.0.0.1:8080 --service-account serviceaccount:default/deploy-bot)
kigumi status --server http://127.0.0.1:8080   # who it acts as: serviceaccount:default/deploy-bot
```

Add `&repository_id=111` to the request URL, a repository other than acme/payments, and the exchange is refused, even with `&repository=acme/payments` too: the rule pins the repository by id, as the auth-token README advises, so a renamed or recreated repository cannot take it.

## Stop and reset

- **Stop:** press Ctrl-C in the terminal running the demo.
- **Reset:** delete `examples/demo/data/`. Users, services created by workflows, run history and downloaded tools are rebuilt on the next run.

## What's inside

| Path | What it is |
|---|---|
| [`kigumi.yml`](kigumi.yml) | The kigumi config, with comments on every plugin |
| [`git-catalog/`](git-catalog) | Services, APIs, workflows, docs and schedules, served from a git repository run.sh creates |
| [`handbook/`](handbook) | The receipts runbook's pages |
| [`git-docs/`](git-docs) | The Payments API guide, served from a git repository run.sh creates |
| [`../../catalog-source-fs/examples/catalog/`](../../catalog-source-fs/examples/catalog) | Teams, people and catalog policies, served from a directory |
| [`policies/`](policies) | Access policies read from files |
| [`dagu/`](dagu) | The Dagu workflows |
| [`templates/`](templates) | The service template create-service renders: `base` for every service, then a directory for each language |
| [`run.sh`](run.sh) | Builds, sets up and starts everything |
| [`smoke.sh`](smoke.sh), [`smoke/`](smoke) | `make smoke`: runs the demo, uses every plugin as each user and fails if any plugin breaks its API contract |

To change the git catalog, edit `git-catalog/`, then restart the demo: `run.sh` commits your changes and the catalog picks them up.

## Smoke test

With the demo stopped, in either repository:

```sh
make smoke
```

It starts the demo with `contractCheck: enforce`, signs in as alice, bob and a guest, uses every plugin, starts a workflow run, then stops the demo. It fails on an unexpected answer or any contract violation. The demo's log is in `data/smoke.log`.

## Troubleshooting

- **"is port … in use?":** something else is on 8080, 5556 or 8090. Stop it and run again.
- **Logs:** `data/dex.log` and `data/dagu.log`. kigumi logs to the terminal.
- **Something looks off:** stop the demo, delete `data/` and run again.
