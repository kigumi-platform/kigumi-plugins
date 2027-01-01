# kigumi demo

Every first-party plugin running together on your machine: sign-in, a software catalog, access rules, workflows with live runs, docs, notifications and an audit trail.

## Run it

You need Go, git and curl. Check out kigumi and this repository side by side, as `kigumi/` and `kigumi-plugins/`. In either one:

```sh
make demo
```

Open **http://127.0.0.1:8080** and sign in as `alice`, password `alicepass`.

The first run builds the plugins and downloads tools, so it takes a few minutes. Later runs start in seconds. To use a kigumi binary you built elsewhere, set `KIGUMI=/path/to/kigumi`.

- **Stop:** press Ctrl-C in the terminal.
- **Start over:** stop the demo and delete `examples/demo/data/`. The next run makes users, repositories and run history again.

## Users

| User | Password | How | Can |
|---|---|---|---|
| `alice` | `alicepass` | Username and password | Everything, as an admin |
| `bob` | `bobpass1` | Username and password | Read what the group dev owns or what is shared, and start and stop workflows |
| `carol@example.com` | `carolpass` | Sign in with Dex (single sign-on) | The same as bob |
| Guest | none | Continue as guest | See Home, and kigumi's docs and API docs |

Bob can find the rest of the catalog, but not open it. It shows as **Limited**. His groups come from the catalog, where `admins` and `dev` are under `engineering`.

**Dagu,** the workflow engine, has its own UI at http://127.0.0.1:8090 (`admin` / `adminpass`). You don't need it: kigumi shows runs and logs itself.

## What to try

| Try | To see |
|---|---|
| [The catalog](#the-catalog) | Services by environment, and what each user may see |
| [Workflows](#workflows) | Forms, runs and who may do what |
| [Repositories and triggers](#repositories-and-triggers) | A push that builds, an image that deploys, an approval |
| [Secrets](#secrets) | Which secrets a team has, and a workflow that uses one |
| [Docs](#docs) | Pages, search and diagrams |
| [Notifications](#notifications) | The inbox, email, webhooks and schedules |
| [Access and tokens](#access-and-tokens) | Policies, API tokens and a CI job without a secret |
| [The audit trail](#the-audit-trail) | Who did what, and copies elsewhere |
| [Metrics and logs](#metrics-and-logs) | Dashboards and traces |

Paths such as `data/` are in `examples/demo`. Run the commands there.

### The catalog

Open **Catalog**.

- **Relations:** open `receipts` and its **Relations** graph.
- **Environments:** open its **Instances** tab. `receipts` runs in production and in development. Compare `receipts-prod` (red) with `receipts-dev` (green). Each depends on the database of its own environment, and takes its owner from `receipts`.
- **API docs:** open `payments-api`, then **Definition**.
- **Who sees what:** sign in as alice, then as bob. The catalog is closed by default. Bob reads what dev owns, the people and teams, the holidays and `payments-api`, which is shared with everyone (`metadata.access`). `ledger` belongs to admins, so he only finds it. He doesn't see the group admins at all.
- **Filled-in fields:** `receipts` has a `team` label marked **default**. A rule in [`git-catalog/defaults.yaml`](git-catalog/defaults.yaml) adds it from the owner. The **Source** tab shows the file as written.

### Workflows

Open **Workflows**.

- **Create a service** makes a git repository from [a template](templates/service), in `data/services/<name>`. The service shows in the catalog a few seconds later. Its **Metadata** card has who created it. The run uses [gomplate](https://docs.gomplate.ca), but any template tool works.
- **Restart a service:** on `receipts-dev`, open the **Workflows** tab and run it. The service and environment are filled in. **View the run** opens its graph, timeline and logs, live.
- **A choice bob can't make:** open **Restart a service** from the Workflows page, as bob and as alice. Production is greyed out for bob: "You don't have permission to use this here". A policy decides that ([`policies/workflows.yaml`](policies/workflows.yaml)), and starting a run with it is refused too.
- **Fields that depend on each other:** as alice, open **Restart a team's service**. Pick the team `dev`, and Service offers only what dev owns. Change the team, and the form removes the service. Bob doesn't see this one, as admins own it.
- **Lists to pick from:** on `receipts`, run **Add a cache**. Hyderabad can't be picked ("Full until March"). The size Large shows only for admins. The lists are in [`kigumi.yml`](kigumi.yml), under `picker-static`.

#### Hold back scheduled runs

**Back up receipts** runs every five minutes and asks [the run gate](../../workflows/docs/run-gate.md) first. The gate needs a token:

1. As bob, open **API tokens**, then **Service account tokens**, and make one for `workflow-gate`.
2. Save it in `data/gate-token`. `make smoke` makes one too.

Without the token, backups go on (`--on-error allow`). With it, the condition **Admitted** on the Workflow's page shows the last answer. The year-end `change-freeze` doesn't stop backups, as they name no production entity.

**Report receipts** is suspended in [`git-catalog/workflows.yaml`](git-catalog/workflows.yaml). Its page shows why. Its scheduled runs show as skipped, and you can still start it. A run started in Dagu's own UI is skipped too, as the gate's account may start only scheduled runs.

### Repositories and triggers

The demo has a stand-in for a git host and an image registry, called forge. It holds the repository `acme/platform` and the image of receipts, and tells kigumi about changes. Make some:

```sh
F="curl -sS --cacert data/forge/cert.pem https://127.0.0.1:8097/-"
$F/push -d '{"branch": "main", "files": ["services/receipts/main.go"], "message": "Faster lookups"}'
$F/pull -d '{"source": "receipts-export", "title": "Export receipts as CSV", "files": ["services/receipts/export.go"], "author": "carol"}'
$F/image -d '{"repository": "acme/receipts", "tag": "v1.6.0"}'
$F/statuses   # the checks kigumi reported on commits
```

- **The push** runs **Build a service**, for receipts only. A change to a Markdown file builds nothing.
- **The pull request** runs its check. The commit gets `kigumi/build`, pending and then success or failure.
- **The image** `v1.6.0` deploys receipts to development. The tag `latest` deploys nothing.
- **Why, or why not:** each Workflow's **Triggers** tab shows what each change started. The runs start as `release-bot`, a service account that dev owns ([`policies/triggers.yaml`](policies/triggers.yaml)).
- **Pull requests and Branches:** `acme-platform` has a tab for each. On `receipts`, **Pull requests** shows only those that change its folder. Bob doesn't see `platform-gitops`, which admins own.

**Approve a deploy.** Push the image tag `v1.7.0-rc.1`. The deploy waits at its `review` step. Open **Runs** on `receipts-dev`: the badge counts it, and the run shows its plan and asks for a ticket. Dev is told under the bell. Alice or bob can approve or reject, but nobody can approve a run they started themselves (the policy `four-eyes`).

**Verify a deploy** starts after every deploy, whichever tool made it. Send one as dev's CI would:

```sh
curl -sS http://127.0.0.1:8080/api/_cap/cdevents.v1/hooks/default/dev-ci \
  -H "X-Ci-Token: $(cat data/event-intake-secrets/default/dev/dev-ci-hook)" -H 'Content-Type: application/json' \
  -d '{"kind": "deploy", "id": "deploy-1", "service": "receipts", "env": "development"}'
```

Send it again with the same `id`, and nothing more starts. The webhook's **Received** tab shows both. The webhook is an entity in [`git-catalog/event-intake.yaml`](git-catalog/event-intake.yaml).

### Secrets

Open **Secrets**. The values are in OpenBao, and kigumi never reads them.

- **Your team's secrets:** as bob, open **Dev secrets** and its folders. He doesn't see the admins' store. Alice sees both.
- **By environment:** open `receipts`, then **Secrets**. Production and development each have their own folder.
- **What needs attention:** as alice, open the repository `platform-gitops`, then **Secrets**. Its deploy key is missing. On `acme-platform`, the token is past the date to change it.
- **Use one:** on `receipts`, run **Publish the receipts client**. kigumi tells the run where the registry token is, and [the step](dagu/publish-receipts.yaml) reads it from OpenBao itself. The log has only the token's length.
- **Go to the value:** a secret's menu has **Open in OpenBao**. Sign in there with the token `demo-root`.

The stores are in [`git-catalog/secret-stores.yaml`](git-catalog/secret-stores.yaml), and who sees them in [`policies/secrets.yaml`](policies/secrets.yaml). OpenBao keeps everything in memory, so each start makes new values. [Secrets](../../guides/secrets.md) shows how to set this up for production.

### Docs

Open **Docs**.

- **kigumi's own docs** come first: the READMEs and `docs/` folders of these repositories.
- **Search** all docs, or one from its sidebar. Try `restarting`, or a typo such as `databse`.
- **Docs of a service:** open `receipts`, then **Docs**, for its runbook ([`handbook/`](handbook)). Links to entities go to the catalog.
- **Diagrams:** the runbook's **Restart the service** has a Mermaid flowchart, and **Database space** a D2 diagram. Switch between light and dark, and they follow.
- **From a git repository:** open `payments-api`, then **Docs**. It is a TechDocs site with `mkdocs.yml` ([`git-docs/`](git-docs)). Its **Webhooks** page has a Mermaid sequence.

**APIs** has kigumi's own APIs. Requests you send there are made as you.

### Notifications

Open the bell, or **Notifications** in **Settings**.

- **Runs:** you hear how your runs ended. **Back up receipts** fails about one time in three, so dev hears of failures and of the next success.
- **Choose:** in **Settings**, choose what reaches your inbox and your email. You also see how your teams' notifications are routed.
- **Silence:** hold back what matches for a while. **Silence** on a notification fills one in.
- **Deliveries:** as alice, see each email and webhook and how it went. **Details** has the request and the route.
- **Email** goes to mailsink, a stand-in that sends nothing on. Teams have a mailbox (`dev@example.com`), and people get what names them.

**A team's routes are files:** [`git-catalog/notify-routing.yaml`](git-catalog/notify-routing.yaml).

| What | Goes to |
|---|---|
| Warnings | Dev's mailbox and pager |
| Workflow failures and recoveries | Dev's chat, in business hours |
| Everything but danger, on Japanese public holidays | Nowhere |

Both webhooks go to hooksink, which checks each signature and logs to `data/hooksink.log`.

**Schedules are files too:** [`git-catalog/schedules.yaml`](git-catalog/schedules.yaml) has dev's business hours and a database maintenance window. `jp-holidays` is worked out by [`tools/jpholidays`](tools/jpholidays/main.go) at each start, from last year to two years ahead. kigumi itself ships no holidays.

### Access and tokens

- **Policies:** as alice, open **Permissions** for roles, bindings and policies. Bob has no such page. They are in [`policies/`](policies) and in the catalog under `kigumi-system`. A change applies in about 10 seconds.
- **Your own policies** go in `data/policies/`, which git ignores. `make smoke` puts a freeze there for a moment.
- **API tokens:** make one in **Settings**, **API tokens**, then call the API as yourself. Alice sees everyone's under **Administration**.

  ```sh
  curl -H "Authorization: Bearer kgm_..." http://127.0.0.1:8080/_kigumi/me
  ```

**A CI job without a stored secret.** The demo's ciissuer signs an ID token, as GitHub Actions does. kigumi trades it for a token of the service account `deploy-bot` that lasts 30 minutes:

```sh
export ACTIONS_ID_TOKEN_REQUEST_URL=http://127.0.0.1:8093/token ACTIONS_ID_TOKEN_REQUEST_TOKEN=$(cat data/ci-request-token)
export KIGUMI_API_TOKEN=$(kigumi auth exchange --server http://127.0.0.1:8080 --github-actions --audience http://127.0.0.1:8080 --service-account serviceaccount:default/deploy-bot)
kigumi status --server http://127.0.0.1:8080   # who it acts as: serviceaccount:default/deploy-bot
```

- **Whom it trusts** is in `spec.federation` of `deploy-bot`, in `catalog-source-fs/examples/catalog/org.yaml`: the main branch and `v*` tags of acme/payments.
- **Where it shows:** under **Service account tokens**, as exchanged by demo-ci.
- **Another repository is refused.** Add `&repository_id=111` to the request URL. It is refused even with `&repository=acme/payments`: the rule names the repository by id, so a renamed one can't take its place.

**Upload an SBOM.** As alice, open **payments** in the catalog, and choose **Upload scan results** in its **⋮** menu. Make a file with `syft scan alpine --output spdx-json=sbom.json`. The page then has an **End of life** card, with who uploaded it. The same item takes what a scanner found, such as the file of `trivy image --format cyclonedx alpine`. CI sends both the same way, as the service account `payments-ci`.

**Which security problem comes first?** Open **Security**. The numbers come from a scan of each image that runs, which [`tools/scanner`](tools/scanner/main.go) sends as a CI job would. Its CVEs are made up, and so are the two public lists, so the demo needs no internet.

- **As alice**, open **Problems** and a CVE to see which services have it. **Accept risk** writes the file for a decision.
- **As bob**, open **receipts**. Its **Security** card shows what to do first. You see the problems of your own team's services, and only the numbers of others.

**Is the code any good?** Open **receipts**. Its **SonarQube** card tells why the quality gate failed, from what a stand-in for SonarQube answers. Analyze it again, with more tests, and the card changes:

```sh
curl --cacert data/forge/cert.pem -X POST https://127.0.0.1:8097/-/analysis -d '{"project":"dev-receipts","newCoverage":91.5}'
```

**Are its licenses allowed?** The **Dependency-Track** card beside it shows each version that runs. Production has a component with a forbidden license, and development no longer does. Its answers are made up too. Upload an SBOM for production, where that component has another license:

```sh
curl --cacert data/forge/cert.pem -X POST https://127.0.0.1:8097/-/sbom -d '{"project":"dev-receipts","version":"1.4.2","license":"MIT"}'
```

### The audit trail

Core records who did what in `data/audit`, chained and signed. Check that nothing was changed:

```sh
kigumi audit verify data/audit
```

Three plugins keep a copy elsewhere (`audit.sinks` in `kigumi.yml`). Here auditstore stands in for those places, and writes to `data/auditstore`:

| Plugin | As | Written to |
|---|---|---|
| audit-sink-http | A log service gets it | `http.jsonl` |
| audit-sink-syslog | A syslog server gets it | `syslog.log` |
| audit-sink-s3 | Locked objects in a bucket | `s3/kigumi-audit/<instance>/`, with each lock in a `.lock` file and the checkpoint keys in `keys/` |

### Metrics and logs

- **Metrics:** http://127.0.0.1:9100/metrics. They aren't on the site's own port, so only who reaches that address can read them.
- **Logs:** on the terminal as text, and in `data/logs/kigumi.log` as JSON, with the plugins' lines. Requests are in `data/logs/access.log`. Both rotate at 10 MB.
- **Traces:** each log line has a `trace_id`. See its spans at `http://127.0.0.1:4318/spans?trace=<trace id>`.
- **Browser telemetry:** every page load sends spans. `curl -s 127.0.0.1:4318/spans | grep kigumi-browser` shows them.

**Dashboards.** With podman or docker on Linux, while the demo runs, from the root of this repository:

```sh
make monitoring         # stop it with make monitoring-stop
```

Open Grafana at http://127.0.0.1:3000 for kigumi's dashboard, without signing in. Prometheus is at http://127.0.0.1:9090, with kigumi's alerts. `GRAFANA_PORT` and `PROMETHEUS_PORT` move them.

Core pushes its metrics every 10 seconds, as [production can](../../../kigumi/docs/observability.md). Nothing scrapes:

```mermaid
flowchart TB
    browser(["Browser pages"]):::user -- "vitals, errors,<br/>spans" --> core(["<b>kigumi core</b><br/>counts kigumi_browser_*"]):::core
    plugins("Plugins"):::plugin -- "their spans" --> sink
    core -- "spans, logs,<br/>metrics" --> sink("<b>tracesink :4318</b><br/>keeps spans and logs<br/>for the smoke test"):::platform
    sink -- "with make monitoring" --> otel("<b>OpenTelemetry<br/>Collector :4320</b><br/>stores nothing"):::platform
    otel -- "metrics" --> prom[("<b>Prometheus :9090</b><br/>stores, runs the rules")]:::data
    otel -. "spans, logs" .-> stores[("<b>Tempo, Loki</b><br/>not in the demo")]:::ext
    prom --> grafana("<b>Grafana :3000</b>"):::ok

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef platform fill:#d977061f,stroke:#d97706,stroke-width:1.5px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
    classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
    classDef ok fill:#16a34a2e,stroke:#16a34a,stroke-width:1.5px
```

The rules and dashboard come from core's `monitoring` folder, copied at each start.

## Services and ports

All of these start and stop with the demo:

| Service | Stands in for | Address |
|---|---|---|
| kigumi | | http://127.0.0.1:8080, metrics on 9100 |
| Dex | Your identity provider | http://127.0.0.1:5556 |
| Dagu | | http://127.0.0.1:8090 |
| OpenBao | Your Vault | http://127.0.0.1:8098, token `demo-root` |
| githttp | A git server for docs | http://127.0.0.1:8091 |
| hooksink | Chat and pager webhooks | http://127.0.0.1:8092 |
| ciissuer | A CI platform's ID tokens | http://127.0.0.1:8093 |
| auditstore | A log service, syslog and S3 | http://127.0.0.1:8094/audit, TCP 127.0.0.1:8095, http://127.0.0.1:8096 |
| forge | A git host and image registry, and the metrics of a database | https://127.0.0.1:8097, GitHub's API at `/api/v3`, certificate in `data/forge/cert.pem` |
| mailsink | A mail server | SMTP on 127.0.0.1:1025 |
| tracesink | An OpenTelemetry collector | http://127.0.0.1:4318, and on to `make monitoring`'s at 4320 |

## Change it

| Path | What it is |
|---|---|
| [`kigumi.yml`](kigumi.yml) | kigumi's config, with comments on every plugin |
| [`git-catalog/`](git-catalog) | Services, APIs, workflows, docs and schedules, served from git |
| [`../../catalog-source-fs/examples/catalog/`](../../catalog-source-fs/examples/catalog) | Teams, people and catalog policies, served from a folder |
| [`policies/`](policies) | Access policies |
| [`dagu/`](dagu) | The Dagu workflows |
| [`templates/`](templates) | The template of **Create a service**: `base`, then a folder for each language |
| [`handbook/`](handbook) | The receipts runbook |
| [`git-docs/`](git-docs) | The Payments API guide, served from git |
| [`run.sh`](run.sh) | Builds, sets up and starts everything |
| [`smoke.sh`](smoke.sh), [`smoke/`](smoke) | The smoke test |

To change a plugin and see it at once, start the demo with `make dev` instead. It builds and restarts a plugin each time you save its source, and [open pages reload](../../../kigumi/docs/plugins/running.md#change-and-restart).

After a change in `git-catalog/`, restart the demo. `run.sh` commits it to the demo's repository, and the catalog picks it up.

## Use PostgreSQL

Plugins keep their records in SQLite files. To try them with [PostgreSQL](../../../kigumi/docs/configuration/database.md), give the demo a user that can make schemas and logins:

```sh
DEMO_POSTGRES_URL=postgres://postgres:...@127.0.0.1:5432/kigumi make demo
```

The first time, the records the demo has are copied to it.

## Smoke test

Stop the demo first. In either repository:

```sh
make smoke
```

It starts the demo, signs in as alice, bob and a guest, uses every plugin and stops the demo. It fails on an unexpected answer, or when a plugin breaks its API contract (`contractCheck: enforce`). The log is in `data/smoke.log`.

`make smoke-postgres`, in this repository, does the same with the records of core and every plugin in PostgreSQL. It starts one in a container, copies the demo's records to it, and at the end back. It needs Podman or Docker.

## Troubleshooting

- **"is port … in use?":** something else uses one of the [ports](#services-and-ports). Stop it and run again.
- **Dex, Dagu or OpenBao doesn't start:** see `data/dex.log`, `data/dagu.log` and `data/openbao.log`. kigumi logs to the terminal.
- **Something looks off:** stop the demo, delete `data/` and run again.
