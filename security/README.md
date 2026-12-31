# security

Tells each team which security problems to fix first in what it runs, and by when.

Scanners find hundreds of problems in a common image, and most never matter. This plugin puts together what all your tools found, and ranks it by three things: whether a problem is attacked, whether it runs in production, and how bad it is. It doesn't scan anything itself.

## Quick start

1. **Add the plugin:**

    ```yaml
    plugins:
      - name: security
        run: ./security/bin/security
        requires: [catalog.v1]
    ```

2. **Give it results.** Add [scan-upload](../scan-upload/README.md), and one step to your CI that sends what your scanner found.

3. **Let it know what runs.** It needs a plugin that knows deployments, such as [deployment-source-argocd](../deployment-source-argocd/README.md) or [deployment-source-workflows](../deployment-source-workflows/README.md). With [registry](../registry/README.md) it also finds the newest image of what was never deployed.

4. **Say what production is.** Set `tier: production` on the [Environments](../catalog/docs/kinds.md) that are. Everything in an Environment without a tier counts as production, to be safe.

### What it may read

The plugin works as itself, `plugin:default/security`. With [permission-rbac](../permission-rbac/README.md), grant it:

| Permission | On | For |
|---|---|---|
| `catalog.entity.read` | Components, Instances, Resources, Repositories and Environments | What there is, and what is production |
| `deployment-source.history.read` | Components, Instances and Resources | Which images run |
| `registry.tag.read` | Repositories | The newest image of what was never deployed |
| `registry.image.read` | | The digest of an image's tag, and its platforms |
| `security-source.image.read` | | What was found in an image |
| `security-source.finding.read` | Components, Instances, Resources and Repositories | What was found in a service or its code |

## What to fix first

Each problem has one of four levels:

| Level | When | Fix within |
|---|---|---|
| **Fix now** | It is known to be attacked and it runs, or it is a secret in the code | 7 days |
| **Fix soon** | It is in production, and critical or likely to be attacked | 30 days |
| **Plan** | It is critical or high, and runs somewhere else or isn't likely to be attacked | 90 days |
| **Later** | The rest | |

Something that isn't deployed yet is less urgent: an attacked problem is **Fix soon** there, a critical one **Plan**, and the rest **Later**. A secret is always **Fix now**, since whoever can read the code has it.

You can change the days, and what counts for **Fix soon**, in the [configuration](#configuration). The names and their order are the same everywhere.

### Two public lists

- **Known to be attacked** comes from the [Known Exploited Vulnerabilities catalog](https://www.cisa.gov/known-exploited-vulnerabilities-catalog) of CISA, the US agency for cybersecurity.
- **Likely to be attacked** comes from [EPSS](https://www.first.org/epss/), by FIRST. It gives each CVE the chance that someone attacks it within 30 days. From 10% on, it counts.

The plugin downloads both once a day. A request tells nothing about you: no image, package or CVE is in it. In a network without internet access, use a mirror or a file, or turn a list off. Levels then go by severity alone.

### When the days start

The days count from when kigumi first saw the problem in that image, or from when the service began to run it, whichever is later. So nobody is late on the day you turn this on.

- A new version that still has the problem doesn't start them again.
- When a problem gets more urgent, the earlier of the two dates counts.
- When it gets less urgent, the date changes after a week. Scores that go up and down don't move it.
- A problem that comes back within 30 days keeps its first day.

## What counts for a service

- **The images it runs,** in every environment. The newest image in its registry counts only while nothing is deployed.
- **Its code,** when someone scanned its Repository. In a shared repository, a file belongs to the service with the deepest `path` that holds it. Files in no service's folder count for the Repository itself.
- **What a tool found in the service itself,** when it knows services and not images.

A Component has the problems of all its Instances, each once. Archived entities are left out.

### Several tools

When two tools find the same vulnerability in the same package, it is one problem, also when they name it differently. If they rate it differently, the worst rating counts.

Problems in code stay apart by tool, since the rules of two tools can't be compared.

### Not scanned isn't safe

A service counts as scanned when every image it runs has a scan that isn't older than [`scanWithin`](#configuration). Otherwise its numbers are told only where they are above 0. A scorecard then shows the check as unknown, and never as passed.

When a tool is away, what it last found stays.

### Images for several platforms

A scan of the whole image counts for each of its platforms. A scan of one platform doesn't count for another.

## Facts for scorecards

[scorecards](../scorecards/README.md) can check these for Components, Instances and Resources:

| Fact | What it is |
|---|---|
| `security.scanned` | Whether all the images it runs were scanned lately |
| `security.oldestScanAt` | When the image that was scanned longest ago was scanned |
| `security.fixNow` | Problems at **Fix now** |
| `security.fixSoon` | Problems at **Fix soon** |
| `security.late` | Problems past their due date |
| `security.mostDaysLate` | For how many days the longest overdue one is late |
| `security.critical` | Problems a tool rates critical |
| `security.high` | Problems a tool rates high |
| `security.secrets` | Secrets in its code. Unknown until all of its code was scanned for them |

## Configuration

| Option | Default | What it does |
|---|---|---|
| `kev.source` | `url` | Where the list of attacked vulnerabilities comes from: `url`, `file` or `off` |
| `kev.url.address` | CISA's | An `https` address with the same content, such as a mirror |
| `kev.url.caFile` | | A PEM file of the certificate authorities to trust for it, besides the system's |
| `kev.file.path` | | A file with the same content. It is read again every five minutes |
| `epss.source` | `url` | The same for the EPSS scores: `url`, `file` or `off` |
| `epss.url.address` | FIRST's | As above. CSV, gzipped or not |
| `epss.url.caFile` | | As above |
| `epss.file.path` | | As above |
| `levels.fixSoon.likely` | `0.1` | From which EPSS score on a problem is likely to be attacked, up to 1 |
| `levels.fixSoon.severities` | `[critical]` | Which severities are **Fix soon** in production. `[]` for none |
| `fixWithin.fixNow` | `7` | Days to fix what is **Fix now** |
| `fixWithin.fixSoon` | `30` | Days for **Fix soon** |
| `fixWithin.plan` | `90` | Days for **Plan** |
| `scanWithin` | `10` | For how many days a scan counts. With weekly scans, leave some days more than a week |
| `maxAgeDays` | `30` | For how many days the plugin goes by what a service last ran, when its deployments can't be read |

A list is refused, and the last one stays, when it can't be read, is over 32 MB, or has over 10% fewer entries.

## Running it

It keeps its records in SQLite or PostgreSQL. [Back them up](../guides/backup.md): the findings come back by themselves within a day, but since when each problem is known does not.

Several replicas can run on PostgreSQL. One does the work, and all answer.

`kigumi status` shows these:

| Condition | False when |
|---|---|
| `ListsCurrent` | A public list couldn't be read yet, or is older than 7 days |
| `SourcesAnswer` | A tool's plugin doesn't answer |
| `ResultsCurrent` | The latest changes aren't in the results yet |

### Metrics

| Metric | What it counts |
|---|---|
| `security_list_reads_total` | Reads of a public list, by `list` (`kev`, `epss`) and `result`: `new`, `unchanged`, `refused` or `error` |
| `security_list_checked_timestamp_seconds` | When the source of a `list` last said that this is the newest |
| `security_list_entries` | Vulnerabilities in a `list` |
| `security_entity_looks_total` | Looks at what an entity runs, by `result`: `deployed`, `newest`, `none` or `error` |
| `security_source_reads_total` | Images and entities a `source` was asked about, by `result`: `ok`, or why not |
| `security_open_problems` | Open problems, by `level`. One that several services have counts for each |
| `security_late_problems` | Those past their due date |
| `security_images` | Images that run, by whether a tool has `scanned` them |
| `security_waiting` | What is due but has to wait, by `what`: `entities`, `subjects`, `places` or `standings` |

Only the replica that does the work has the last four.
