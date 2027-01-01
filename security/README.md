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
        config:
          globalNamespaces: [kigumi-system]   # only the people who run kigumi write here
    ```

2. **Give it results.** Add [scan-upload](../scan-upload/README.md), and one step to your CI that sends what your scanner found.

3. **Let it know what runs.** It needs a plugin that knows deployments, such as [deployment-source-argocd](../deployment-source-argocd/README.md) or [deployment-source-workflows](../deployment-source-workflows/README.md). With [registry](../registry/README.md) it also finds the newest image of what was never deployed.

4. **Say what production is.** Set `tier: production` on the [Environments](../catalog/docs/kinds.md) that are. Everything in an Environment without a tier counts as production, to be safe.

5. **Show it on services.** Put the card and the badge on their pages, in the catalog's [`entityPage`](../catalog/docs/entity-pages.md):

    ```yaml
    entityPage:
      badges: [security/problems]
      layouts:
        - name: services
          match: {kinds: [component], types: [service]}
          cards: [catalog/metadata, security/summary]
    ```

The guide [Fix what matters first](../guides/security.md) goes on from here: who sees what, a scorecard, and bringing it to your teams.

### What it may read

The plugin works as itself, `plugin:default/security`. With [permission-rbac](../permission-rbac/README.md), grant it:

| Permission | On | For |
|---|---|---|
| `catalog.entity.read` | Components, Instances, Resources, Repositories, Environments, Groups and RiskAcceptances | What there is, whose it is, what is production, and which risks are accepted |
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

## What people see

Everyone sees the services they can read in the catalog, and how many problems each has. Which problems those are takes a permission, since the list helps an attacker too.

### Who sees the problems

| Permission | On | For |
|---|---|---|
| `security.finding.read` | Components, Instances, Resources and Repositories | Which problems a service has, and where |
| `security.image.read` | | The [list of images](#scan-what-runs) that run |

With [permission-rbac](../permission-rbac/README.md), this policy gives the problems to the teams that own a service, and to those above them:

```yaml
apiVersion: rbac.kigumi/v1
kind: Policy
metadata: {name: security-problems-for-owners}
spec:
  rules:
    - effect: allow
      subjects: ["*"]
      permissions: [security.finding.read]
      resources: {types: [catalog-entity]}
      when: ownerDepth >= 0
```

### On an entity's page

- **The Security card** shows how many problems there are at each level, and what to do first: "Update ledger-client to 2.8.2" can solve several at once. **See all problems** lists every one, with the reason for its level.
- **The badge** under the title shows **Fix now**, or **Overdue** when a due date has passed. Its hover text tells how many problems. There is no badge otherwise.

### The Security page

The page in the menu is about all the services you can see. Filter it by team, system or environment.

The chart **Over time** shows whether it gets better: the open problems on each of the last 90 days. Choose a level to see it alone.

| Tab | What it answers |
|---|---|
| **Services** | Which services need work first? |
| **Problems** | Where is this CVE? Open one for the services that have it, those free of it, and those nobody scanned |
| **Accepted** | Which problems need no fix, who decided so, and until when? |
| **Not scanned** | What don't we know about, and why? |
| **Teams** | How did each team stand, today or on a day you choose? |

**Download CSV** saves the tab you are on, with its filters. On **Teams** it is a report by team, for example for an audit.

**Accept risk**, on a problem's page, writes the [`RiskAcceptance`](#accept-a-risk) for you to copy or download. It changes nothing by itself: add the file to your catalog's repository.

### In the calendar

With the [calendar](../calendar/README.md) plugin, the layer **Security due dates** has the day by which each service's problems are to be fixed, for the services whose problems you can see. People turn it on themselves.

### Notifications

With a plugin that sends notifications, such as [notifications](../notifications/README.md), teams hear about what they own:

| Topic | When | At most |
|---|---|---|
| `fix-now` | There is something new to **Fix now** | One an hour |
| `new-problems` | There is something new to **Fix soon** | One a day |
| `late` | Problems are past their due date | One a week |
| `acceptance-ending` | An [accepted risk](#accept-a-risk) ends within 14 days, or has ended | One a day |
| `not-scanned` | Something that was scanned hasn't been for 3 days | One a week |

- **One for the whole team.** What comes up in between waits for the next one. So a new plugin, scanner or list brings one summary, and not one notification for each problem.
- **No problem is named.** Notifications go to everyone in a group, and to mail and chat. They have how many problems there are, in which services and until when. The link opens the page, which shows the rest to those who can see it.
- **Nothing is told twice.** A problem that is gone for a while and comes back isn't new.

[`notify.topics`](#configuration) turns topics off for everyone. Each person chooses theirs in their settings.

### On the command line

```sh
kigumi security show checkout             # what to fix in one service
kigumi security list --owner shop         # how a team's services stand
kigumi security problem CVE-2021-44228    # who has it, and until when to fix it
```

[The command line's docs](../../kigumi/docs/cli.md#see-what-to-fix-first) have the flags.

## Scan what runs

A CI job can ask which images to scan, so that nobody keeps a list:

```sh
curl -H "Authorization: Bearer $TOKEN" "$KIGUMI/api/security/images?format=text"
```

Each line is an image by its digest, once, however many services run it. The caller needs `security.image.read`. [This job](../scan-upload/examples/scan-images.yaml) scans them all each night.

## Accept a risk

Not every problem has to be fixed. Say so with a `RiskAcceptance` in the catalog. It goes through review like any other change, and the problem then stops counting:

```yaml
apiVersion: security.kigumi/v1
kind: RiskAcceptance
metadata:
  name: receipts-xz
  namespace: default
spec:
  owner: payments
  problem: CVE-2027-1234
  packages: ["pkg:deb/debian/xz-utils"]
  appliesTo:
    entities: [component:default/receipts]
  decision: acceptRisk
  reason: It only reads files we write ourselves. The new base image comes in March.
  until: "2027-03-31"
  link: https://wiki.example.com/risk/42
```

To add the kind to the catalog, put the plugin's `schemas` folder in the catalog's [`extraKindSchemas`](../catalog/README.md#extra-kinds).

There are three decisions:

| `decision` | Means | `until` |
|---|---|---|
| `acceptRisk` | It is a problem, and you live with it for now | Needed |
| `notAffected` | It can't be used in your service | If you like |
| `falsePositive` | The tool is wrong | If you like |

After `until`, the problem counts again. Its days never stopped, so it can be late at once.

### Who can decide

- **A team** decides about what it owns. The `owner` has to own everything the decision is for, or be a parent group of its owner. A `match` takes only what the owner owns.
- **Administrators** decide about anything, in one of the plugin's [`globalNamespaces`](#configuration).
- **At Fix now, only administrators** can decide. When a problem that a team accepted becomes known to be attacked, it counts again that day.

Anyone who can change the catalog's files can write any `owner`. Review these files, for example with your git host's code owners.

### For how long

A risk can be accepted for 14 days at **Fix now**, 90 at **Fix soon** and 365 at the other levels. When a problem gets more urgent, the shorter time counts from that day. You can change this in the [configuration](#configuration).

### What it covers

- **One problem.** There is no wildcard. Any of a vulnerability's names will do, such as its CVE or GHSA.
- **`packages`** limits it to some packages, so that the same CVE in another one still counts.
- **`files`** is needed for a problem in code. The same mistake in another file still counts. A folder ends in `/`:

```yaml
apiVersion: security.kigumi/v1
kind: RiskAcceptance
metadata:
  name: test-keys
  namespace: kigumi-system
spec:
  owner: admins
  problem: generic-api-key
  files: [services/receipts/testdata/]
  appliesTo:
    entities: [component:default/receipts]
  decision: falsePositive
  reason: Made-up keys for tests.
```

- **A Component** stands for all its Instances. Name an Instance to decide for that one alone.

### Check it before you merge

`kigumi catalog validate --server` tries the decision and tells when it wouldn't count, ends earlier than it says, or nothing has the problem. It tries it only on services where you have `security.finding.read`, since the answer tells what problems they have.

Everyone who can read a RiskAcceptance in the catalog sees which problem which service has. Limit who can read them if that matters to you.

### How it connects

<!-- kinds: Made from the schemas by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this part. -->

```mermaid
flowchart TB
    riskacceptance_security_kigumi("<b>RiskAcceptance</b>"):::plugin
    group("<b>Group</b>"):::core
    user("<b>User</b>"):::user
    component("<b>Component</b>"):::plugin
    instance("<b>Instance</b>"):::plugin
    resource("<b>Resource</b>"):::data
    repository("<b>Repository</b>"):::ext

    riskacceptance_security_kigumi -- "ownedBy" --> group
    riskacceptance_security_kigumi -- "ownedBy" --> user
    riskacceptance_security_kigumi -- "acceptsRiskFor" --> component
    riskacceptance_security_kigumi -- "acceptsRiskFor" --> instance
    riskacceptance_security_kigumi -- "acceptsRiskFor" --> resource
    riskacceptance_security_kigumi -- "acceptsRiskFor" --> repository

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
    classDef ext fill:#64748b14,stroke:#64748b,stroke-width:1.5px,stroke-dasharray:4 3
```

<!-- /kinds -->

### RiskAcceptance

| Field | What it is |
|---|---|
| `spec.owner` | Who answers for the decision, a group or a user |
| `spec.problem` | A CVE, or the id of a tool's rule |
| `spec.packages` | Only in these packages, as package URLs without a version |
| `spec.files` | Only in these files of the Repository, or folders that end in `/` |
| `spec.appliesTo` | Either `entities` or `match` |
| `spec.appliesTo.entities` | Components, Instances, Resources and Repositories |
| `spec.appliesTo.match` | A [selector](../../kigumi/docs/catalog-entities/selectors.md) with `kinds` |
| `spec.decision` | `acceptRisk`, `notAffected` or `falsePositive` |
| `spec.reason` | Why, up to 500 characters |
| `spec.until` | The last day it counts |
| `spec.link` | An `https` page with more |

### Decisions made in a tool

When somebody accepted a problem in the tool that found it, or marked it as false there, it doesn't count here either. Nobody has to review such a decision, so it never lowers a **Fix now**. You can change both in the [configuration](#configuration).

### Audit events

| Event | When | Fields |
|---|---|---|
| `security.risk.accepted` | A RiskAcceptance began to count | `problem`, `decision`, `owner`, `entities`, `total`, `until`, `link` |
| `security.risk.changed` | It, or what it is for, changed | The same |
| `security.risk.ended` | It no longer counts | The same, and `why`: `expired`, `removed` or `invalid` |

A decision counts only once it is in the audit log. Who merged it is in your git host's history.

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
| `security.accepted` | Problems that don't count because somebody [decided so](#accept-a-risk). The numbers above leave them out |
| `security.secrets` | Secrets in its code. Unknown until all of its code was scanned for them |

## Configuration

| Option | Default | What it does |
|---|---|---|
| `globalNamespaces` | none | Namespaces whose RiskAcceptances can be for anything, such as `kigumi-system`. Let only the people who run kigumi write there. `default` is refused: anyone can add entities there |
| `acceptance.maxDays.fixNow` | `14` | For how many days a risk can be accepted at **Fix now** |
| `acceptance.maxDays.fixSoon` | `90` | At **Fix soon** |
| `acceptance.maxDays.plan` | `365` | At **Plan** |
| `acceptance.maxDays.later` | `365` | At **Later** |
| `acceptance.platformOnly` | `[fixNow]` | At which levels only administrators can decide: `fixNow`, `fixSoon`, `plan`, `later`. `[]` for none |
| `acceptance.fromTools` | `true` | Whether decisions made in a tool count |
| `acceptance.fromToolsFixNow` | `false` | Whether they also count at **Fix now** |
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
| `notify.topics` | all | Which [notifications](#notifications) are sent: `fix-now`, `new-problems`, `late`, `acceptance-ending`, `not-scanned`. `[]` for none |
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
| `security_decided_problems` | Problems that don't count because somebody decided so, `by` `acceptance` or `tool` |
| `security_acceptances` | RiskAcceptances that are applied |
| `security_images` | Images that run, by whether a tool has `scanned` them |
| `security_validations_total` | Checks of RiskAcceptances, by `mode`: `load` or `check` |
| `security_notifications_total` | Notifications to teams, by `topic` and `result`: `sent`, `refused`, `failed` (tried again) or `not_installed` |
| `security_waiting` | What is due but has to wait, by `what`: `entities`, `subjects`, `places` or `standings` |

Only the replica that does the work has the numbers of problems, RiskAcceptances, images and what waits.
