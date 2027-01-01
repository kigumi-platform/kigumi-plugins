# scorecards

Measures your services against the standards you write as code, such as what a service needs before it is ready for production.

A standard is a `Scorecard` entity: which entities it is for, its checks, and the levels they lead to. It lives in git and is reviewed like any other change. It measures and blocks nothing.

## Quick start

Add the plugin, and tell the catalog about its kinds:

```yaml
plugins:
  - name: catalog
    config:
      extraKindSchemas: [../scorecards/schemas]   # Scorecard, RatingScale, ScorecardExemption
  - name: scorecards
    run: ./scorecards/bin/scorecards
    requires: [catalog.v1]
    config:
      globalNamespaces: [kigumi-system]   # only the platform's owners write here
```

The plugin reads the catalog as itself. With [permission-rbac](../permission-rbac/README.md), grant `plugin:default/scorecards` the permission `catalog.entity.read` on what your scorecards are for, on their own three kinds, and on Environments.

Then add a scorecard to your catalog:

```yaml
apiVersion: scorecard.kigumi/v1
kind: Scorecard
metadata:
  name: production-ready
  namespace: kigumi-system
  title: Production ready
spec:
  owner: admins
  match: {kinds: [component], types: [service]}
  checks:
    - id: in-a-system
      title: Belongs to a system
      level: bronze
      expression: has(entity.spec.system)
      message: Set spec.system to the system it is part of.
    - id: deployed-recently
      title: Deployed in the last 30 days
      level: silver
      expression: now - facts.deployments.lastSucceededAt < duration("720h")
      message: Deploy it. A service that is deployed often is easier to fix in a hurry.
    - id: no-critical-vulnerabilities
      title: No critical vulnerabilities
      level: gold
      expression: facts.vulnerabilities.critical == 0
      message: Update what the scan names.
```

A service that is in a system and was deployed last week, but has a critical vulnerability, is Silver.

[`examples/scorecards.yaml`](examples/scorecards.yaml) has more, with a company's own levels, a grade and an exemption.

## What it does and doesn't do

- **It never blocks.** To tell that an entity is wrong and fail CI, write a `ValidationRule` for [catalog-validation](../catalog-validation/README.md).
- **It measures services, not people.** A scorecard can't be for users or service accounts.
- **Unknown is not failed.** When a fact is missing or too old, the check is unknown.

## Levels

A scorecard's `scale` gives its levels. Four are built in:

| Preset | Levels |
|---|---|
| `medals` | Bronze, Silver, Gold |
| `letters` | F, D, C, B, A |
| `numbers` | 1, 2, 3, 4, 5 |
| `pass` | Passed |

Without a `scale`, a scorecard uses [`defaultScale`](#configuration), which is `medals` unless you change it.

To have your own names and colors, write a `RatingScale` once and use it in every scorecard, with `scale: {ref: kigumi-system/acme}`:

```yaml
apiVersion: scorecard.kigumi/v1
kind: RatingScale
metadata: {name: acme, namespace: kigumi-system}
spec:
  owner: admins
  unrated: Not started
  levels:
    - {id: starter, title: Starter, color: orange, minScore: 40}
    - {id: ready, title: Ready, color: blue, minScore: 70}
    - {id: excellent, title: Excellent, color: green, minScore: 90}
```

Checks and goals name a level by its `id`. So you can change a title or color at any time. A change that removes an `id` still in use fails `kigumi catalog validate`.

### Two ways to reach a level

- **`method: checks`,** the default, is a ladder. An entity has a level when it passes every check of that level and of those below.
- **`method: score`** is a grade. The score is the share of the checks' `weight` that passes, from 0 to 100 and rounded down. A level starts at its `minScore`. A check with a `level` is needed for that level, whatever the score.

What each result means:

| Result | On the ladder | In the score |
|---|---|---|
| Pass | Counts | Counts as passed |
| Fail | Keeps the entity below the check's level | Counts as failed |
| Unknown | Keeps it below the check's level | Doesn't count |
| Exempt | Counts as a pass | Counts as passed |
| Not applicable (`when` is false) | Doesn't count | Doesn't count |
| Upcoming (before `startsOn`) | Doesn't count | Doesn't count |

With the method `score`, an entity has "Not enough data" when less than `minKnown` percent of the weight is known.

## Expressions

`expression` and `when` are [CEL](https://cel.dev), and read:

- **`entity`:** the entity as the catalog answers it, with full refs and relations.
- **`facts`:** what plugins know about it, each by its whole name, such as `facts.vulnerabilities.critical`.
- **`now`:** the time.

```cel
// Has a description.
entity.metadata.?description.orValue("") != ""

// Deployed in the last 30 days. Never deployed fails.
now - facts.deployments.lastSucceededAt < duration("720h")

// Was deployed at least once.
facts.deployments.lastSucceededAt != null

// Is part of the payments domain, at any depth.
within(entity, "domain:payments")

// Runs in production: good for a when.
tier(entity) == "production"
```

They have [the functions every kigumi expression has](../guides/expressions.md#functions). An expression can cost at most 10000.

A fact is in one of three states:

- **Known:** it has a value, and is not older than its plugin allows.
- **None (`null`):** the plugin looked and there is nothing, such as for a service that was never deployed. An expression that needs a value then fails. To treat it another way, compare with `null`.
- **Unknown:** no plugin has an answer, or the answer is too old. The check is unknown, unless the rest of the expression decides it.

An expression that can't be worked out, such as one that reads a field that isn't there, is unknown too. Write `has(entity.spec.system)` first, or `entity.spec.?system.orValue("")`.

### Where facts come from

These plugins offer facts:

| Fact | Plugin |
|---|---|
| `facts.catalog.errors`, `facts.catalog.warnings` | [catalog](../catalog/docs/reference.md#in-a-scorecard) |
| `facts.deployments.lastSucceededAt`, `facts.deployments.lastProductionAt`, `facts.deployments.failing`, `facts.deployments.healthy`, `facts.deployments.inSync` | [deployments](../deployments/README.md#in-a-scorecard) |
| `facts.docs.count`, `facts.docs.pages`, `facts.docs.brokenLinks` | [docs](../docs/README.md#in-a-scorecard) |
| `facts.endOfLife.daysLeft`, `facts.endOfLife.osDaysLeft`, `facts.endOfLife.runtimeDaysLeft`, `facts.endOfLife.databaseDaysLeft`, `facts.endOfLife.vendorDaysLeft`, `facts.endOfLife.ended`, `facts.endOfLife.softwareKnown` | [end-of-life](../end-of-life/README.md#in-a-scorecard) |
| `facts.licenses.violations`, `facts.licenses.warnings`, `facts.licenses.checkedAt` | [dependencytrack](../dependencytrack/README.md#facts) |
| `facts.quality.gatePassed`, `facts.quality.coverage`, `facts.quality.newCoverage`, `facts.quality.duplication`, `facts.quality.reliabilityRating`, `facts.quality.maintainabilityRating`, `facts.quality.analyzedAt` | [sonarqube](../sonarqube/README.md#facts) |
| `facts.runs.lastStartedAt`, `facts.runs.lastSucceededAt`, `facts.runs.lastFailed` | [workflows](../workflows/README.md#in-a-scorecard) |
| `facts.security.scanned`, `facts.security.oldestScanAt`, `facts.security.fixNow`, `facts.security.fixSoon`, `facts.security.late`, `facts.security.mostDaysLate`, `facts.security.critical`, `facts.security.high`, `facts.security.accepted`, `facts.security.secrets` | [security](../security/README.md#facts-for-scorecards) |

Any plugin can offer facts with the contract `fact-source.v1`. [Facts about entities](../../kigumi/docs/plugins/providing.md#facts-about-entities) shows how to write one.

When several plugins offer the same fact, the first in `kigumi.yml` that has a value counts. `GET /_kigumi/health` tells when one doesn't answer, or offers a fact with another type than the first.

## Exemptions

An exemption excuses entities from some checks, with a reason and an end:

```yaml
apiVersion: scorecard.kigumi/v1
kind: ScorecardExemption
metadata: {name: legacy-billing, namespace: kigumi-system}
spec:
  owner: admins
  scorecard: kigumi-system/production-ready
  checks: [deployed-recently]
  match: {kinds: [component], names: [legacy-billing]}
  reason: It is replaced this year, so it only gets security fixes.
  expires: 2026-12-31
```

It is in the scorecard's own namespace. So whoever answers for a scorecard decides who is exempt, and a team can't excuse itself from the platform's standards.

Fourteen and three days before it ends, whoever answers for it and the owners of what it excuses [are told](#notifications).

## Which entities a scorecard is for

A scorecard is for the entities of its own namespace that its `match` selects. One in a [global namespace](#configuration) is for every namespace. So a team can write scorecards for itself, never for another team.

`match` is an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors). It can't use `me` or `my-groups`, since a result is the same for everyone.

### Who can see a scorecard

A scorecard is an entity, so people see the ones they can read in the catalog. Share a platform's scorecard with everyone it measures, with [`metadata.access`](../permission-rbac/docs/policies.md#resource-side-grants-metadataaccess):

```yaml
metadata:
  name: production-ready
  namespace: kigumi-system
  access:
    - {role: everyone, permissions: [catalog.entity.read]}
```

## Where people see results

**On an entity's page,** the Scorecards card on the Overview shows its level on each scorecard, how many checks pass and what to fix for the next level. The one with `badge: true` comes first. "See all checks" opens every check with the facts behind it, and the history. A tab shows the same as the dialog.

A scorecard with `badge: true` can show its level beside the entity's kind, such as Gold. [Put `scorecards/level` in the catalog's `entityPage.badges`](../catalog/docs/entity-pages.md) for that.

**On the Scorecards page,** in the menu, you see one scorecard for the whole catalog:

- How many entities are at each level. Point at a level to see it in every bar, or at a part of a bar for its numbers.
- The goals, with how many entities are there already.
- The checks that most entities still have to fix.
- The levels in each system, domain or team, the ones with most to do first. An entity counts in every system and domain it is inside.
- The entities, with what each one fixes next.

Filter by team, by the system or domain they are part of, or by name. Click a level, a part of a bar or a check to list only its entities. The address holds what you chose, so you can share it. "Download CSV" has the entities you listed, on all pages.

Everyone sees only what they can read in the catalog, and the numbers count only that. So two people can see different numbers.

### Check again

Every scorecard is applied to the whole catalog each hour, and to an entity seconds after it changes. "Check again" does it for a scorecard right away, at most once a minute. It needs the permission `scorecards.check.start` on the Scorecard. The [audit trail](../audit/README.md) records it as `scorecards.check.start`.

## Notifications

With a plugin that sends notifications, such as [notifications](../notifications/README.md), owners hear when something of theirs needs them:

| Topic | Who gets it, and when |
|---|---|
| `level-dropped` | The entity's owner, when it dropped to a lower level. It says what to fix. |
| `scorecard-changed` | The same, when the scorecard, its levels or an exemption is why. |
| `goal-near` | The owners of what isn't at a goal's level yet, 14 and 3 days before its date. |
| `exemption-ending` | Whoever answers for the exemption and the owners of what it excuses, 14 and 3 days before its last day. |

- **One notification for each owner and scorecard.** A stricter scorecard that lowers 40 services of a team is one notification.
- **It waits two minutes.** What is back at its level by then isn't told. If notifications can't be sent for a day, what waited is dropped.
- **Unknown is told too,** when it lowers a level, such as after a fact got too old. "Not enough data" isn't a lower level.
- **Owners read the scorecard's title and its checks,** also when they can't see the Scorecard in the catalog. They never read a fact's value.
- **Turn it off** for a scorecard you are still trying out, with `notify: false`. Each person chooses their topics in their settings.

[`notify`](#configuration) sets the days.

## Results in the API

The plugin keeps how each entity does on each scorecard that is for it:

```sh
curl -H "Authorization: Bearer $TOKEN" https://kigumi.example.com/api/_cap/scorecard.v1/entities/component/default/checkout/results
```

```json
{"complete": true, "items": [{
  "scorecard": "scorecard.scorecard.kigumi:kigumi-system/production-ready",
  "state": "rated", "level": "silver", "score": 66, "since": "2027-03-02T09:14:00Z",
  "next": {"level": "gold", "checks": ["no-critical-vulnerabilities"]},
  "checks": [{"id": "no-critical-vulnerabilities", "status": "fail", "facts": [{"name": "vulnerabilities.critical", "value": 2, "observedAt": "2027-03-02T09:14:00Z"}]}]
}]}
```

`next` is the level above, and the checks to fix for it. You see results of entities you can read, on scorecards you can read. The value of a sensitive fact is never shown.

### When results change

| What happens | When results follow |
|---|---|
| An entity changes, or a plugin tells that its facts did | In a few seconds |
| Hundreds of entities change at once | In a minute or two |
| A scorecard, its scale or an exemption changes, or an exemption or a `startsOn` date comes due | In a few seconds, and longer for a large catalog |
| A plugin that offers facts was down or still starting, and is back | In seconds when it tells so, else in a minute or two, and up to an hour after a long time away |
| Something no event told of, such as a fact that got too old | Within an hour |

**When a plugin that offers facts is down,** its last facts count until they are too old, also after a restart. Then the check is unknown. While the catalog is still loading, no result changes.

Open pages of the owners of the entity and of the scorecard follow in a few seconds. Others follow in a few minutes.

### Events

The plugin publishes `scorecard.result.changed.v1` when how an entity does changed. Its subject is the entity, and its data names the scorecard. When more than 200 entities change together, there is one event, and its subject is the scorecard.

It can leave kigumi. Subscribe with an [`EventSubscription`](../notify-webhook/README.md) to tell another tool, which then asks the API above.

### On the command line

```sh
kigumi scorecard show checkout
kigumi scorecard explain checkout --scorecard production-ready
```

`explain` lists the checks that don't pass, with the facts behind them. See [the command line](../../kigumi/docs/cli.md#look-at-scorecards).

### History

`/changes?scorecard=<ref>` after an entity's path lists when its level, state or score changed, with the reason:

| Reason | What changed |
|---|---|
| `entity` | The entity itself |
| `fact` | A fact, or something else the checks read |
| `scorecard` | The scorecard, its scale, an exemption or a date |

So a team can tell a stricter rule from a service that got worse. The plugin keeps these changes, and each day's number of entities on each level, for 400 days, also when the scorecard is gone for a while.

## Changing a scorecard

`kigumi catalog validate --server` checks the scorecards, scales and exemptions in a change: the expressions, the facts, the levels and the ids. It also tells what merging it would do:

```text
scorecards.yaml:1: warning: scorecard.scorecard.kigumi:kigumi-system/production-ready:
  merged, this scorecard would change the level of 12 entities (2 up, 10 down),
  8 in default, 4 in team-a. (scorecards)
```

- You get counts and namespaces, never names. Whoever reads the CI log might not be allowed to see the entities.
- Facts that are marked sensitive are left out as unknown, since the counts could give their values away.
- At most 20,000 entities for each scorecard are tried, for up to 9 seconds. If there are more, it says so.
- Exemptions in the catalog count. A change to an exemption alone shows no counts.

To make a scorecard stricter without a surprise, give the new check a `startsOn` date. Until then it lowers no level.

## The kinds

<!-- kinds: Made from the schemas by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this part. -->

```mermaid
flowchart TB
    ratingscale_scorecard_kigumi("<b>RatingScale</b>"):::plugin
    group("<b>Group</b>"):::core
    user("<b>User</b>"):::user
    scorecard_scorecard_kigumi("<b>Scorecard</b>"):::plugin
    scorecardexemption_scorecard_kigumi("<b>ScorecardExemption</b>"):::plugin

    ratingscale_scorecard_kigumi -- "ownedBy" --> group
    ratingscale_scorecard_kigumi -- "ownedBy" --> user
    scorecard_scorecard_kigumi -- "ownedBy" --> group
    scorecard_scorecard_kigumi -- "ownedBy" --> user
    scorecard_scorecard_kigumi -- "ratesWith" --> ratingscale_scorecard_kigumi
    scorecardexemption_scorecard_kigumi -- "ownedBy" --> group
    scorecardexemption_scorecard_kigumi -- "ownedBy" --> user
    scorecardexemption_scorecard_kigumi -- "exemptsFrom" --> scorecard_scorecard_kigumi

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
```

<!-- /kinds -->

### Scorecard

| Field | Description |
|---|---|
| `spec.owner` | Who answers for it, a group or a user (`user:<name>`). Required. |
| `spec.match` | [Which entities it is for](#which-entities-a-scorecard-is-for), with 1 to 20 `kinds`. Required. |
| `spec.method` | `checks`, the default, or `score`: [how a level is reached](#two-ways-to-reach-a-level). |
| `spec.scale` | The [levels](#levels): one of `preset`, `ref` and `levels`. |
| `spec.scale.preset` | A built-in scale. |
| `spec.scale.ref` | A `RatingScale` in the same namespace or a global one. |
| `spec.scale.levels` | Levels of its own, as in a [RatingScale](#ratingscale). |
| `spec.scale.unrated` | With `levels`, what to call an entity below the first one. |
| `spec.minKnown` | With `method: score`, the percentage of the weight that must be known for a level. 80 by default. |
| `spec.checks` | 1 to 50 checks. Required. |
| `spec.checks[].id` | What exemptions and the history call the check. A new id is a new check. Required. |
| `spec.checks[].title` | What people see, up to 80 characters. Required. |
| `spec.checks[].level` | The id of the level that needs it. Without one, it only counts in the score. |
| `spec.checks[].weight` | How much it counts in the score, 1 to 100. 1 by default. |
| `spec.checks[].when` | An expression, true for the entities the check is for. |
| `spec.checks[].expression` | An [expression](#expressions), true when the entity passes. Required. |
| `spec.checks[].message` | What to do to pass, up to 300 characters. Required. |
| `spec.checks[].url` | Where to read more. |
| `spec.checks[].startsOn` | The day it starts to count, such as `2026-06-01`, in [kigumi's time zone](../../kigumi/docs/time-zones.md). |
| `spec.goals` | Up to 20 goals: what to reach by when. |
| `spec.goals[].id` | Unique in the scorecard. Required. |
| `spec.goals[].title` | What people see. Required. |
| `spec.goals[].level` | The id of the level to reach. Required. |
| `spec.goals[].by` | The last day to reach it. Required. |
| `spec.goals[].percent` | How many of the entities must reach it. 100 by default. |
| `spec.goals[].match` | Which of the scorecard's entities it is for. All by default. |
| `spec.notify` | [Tell owners](#notifications) when a level drops, and when a goal or an exemption is due. `true` by default. |
| `spec.badge` | Show the level as a badge on the entities' pages. Only in a global namespace. |

### RatingScale

| Field | Description |
|---|---|
| `spec.owner` | Who answers for it, a group or a user. Required. |
| `spec.levels` | 1 to 10 levels, lowest first. Required. |
| `spec.levels[].id` | What scorecards call the level. Required. |
| `spec.levels[].title` | What people see, up to 40 characters. Required. |
| `spec.levels[].color` | `gray`, `red`, `orange`, `yellow`, `lime`, `green`, `teal`, `blue`, `purple`, `pink`, `bronze`, `silver` or `gold`. Required. |
| `spec.levels[].icon` | One of kigumi's icons. |
| `spec.levels[].minScore` | The score the level starts at. Every level needs one for `method: score`. |
| `spec.unrated` | What to call an entity below the first level. `Not rated` by default. |

### ScorecardExemption

| Field | Description |
|---|---|
| `spec.owner` | Who answers for it, a group or a user. Required. |
| `spec.scorecard` | The scorecard, in the exemption's own namespace, as `<namespace>/<name>`. Required. |
| `spec.checks` | The ids of the checks it is about. Required. |
| `spec.match` | Which entities it excuses, with `kinds`. Required. |
| `spec.reason` | Why, up to 500 characters. Required. |
| `spec.expires` | The last day it counts, at most a year ahead. Required. |

## Configuration

| Key | Default | Description |
|---|---|---|
| `globalNamespaces` | none | Namespaces whose scorecards are for every namespace, such as `kigumi-system`. Every scorecard can use their scales. |
| `defaultScale` | `{preset: medals}` | The levels of a scorecard without a `scale`: a `preset`, or a `ref` to a `RatingScale` in a global namespace. |
| `notify.goalDays` | `[14, 3]` | How many days before a goal's date owners [are told](#notifications). `0` is the day itself, and `[]` tells nobody. |
| `notify.exemptionDays` | `[14, 3]` | The same, before an exemption's last day. |

A scorecard in a global namespace rates the whole catalog. Let only the people who run kigumi write there. `default` is refused: anyone can add entities there.

## Records and replicas

The plugin keeps results, history and the last facts in its [database](../../kigumi/docs/configuration/database.md). Look after it with `scorecards db`. If you lose it, results are worked out again, but the history is gone, and dates that were told of can be told again. See [Backup](../guides/backup.md).

Of several replicas, one works out the results and sends the notifications. When it stops, another takes over. Every replica answers people.

The health condition `ResultsCurrent` is false while results can't be brought up to date. People then see the last ones.

## Metrics

The plugin serves its metrics to core, which adds them to `/_kigumi/metrics` with `plugin="scorecards"`. It also serves [the SDK's](../sdk/README.md#the-sdks-metrics).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `scorecards_entities` | gauge | `kind` (`scorecard`, `ratingscale`, `scorecardexemption`), `state` (`applied`, `invalid`) | What the catalog has. An `invalid` one is not applied until it is fixed |
| `scorecards_fact_reads_total` | counter | `source`, `result` (`success`, `error`) | Times a plugin was asked for facts |
| `scorecards_validations_total` | counter | `mode` (`load`, `check`) | Requests to check scorecards, scales or exemptions: `load` as the catalog loads, `check` for a change before it is merged |
| `scorecards_validation_duration_seconds` | histogram | `mode` | How long such a request takes. `check` includes trying the change on the catalog |
| `scorecards_problems_total` | counter | `mode`, `severity` (`error`, `warning`) | Problems found |
| `scorecards_results` | gauge | `scorecard`, `state` (`rated`, `notEnoughData`, `notApplicable`), `level` | Entities on each level, which is empty below the first. Only the replica that works out the results has it |
| `scorecards_measured_total` | counter | | Times an entity was measured on a scorecard |
| `scorecards_changes_total` | counter | `reason` (`scorecard`, `entity`, `fact`) | Results that changed level, state or score |
| `scorecards_notifications_total` | counter | `topic`, `result` (`sent`, `refused`, `failed`, `not_installed`) | Notifications to owners. A `failed` one is sent again |
| `scorecards_sweep_duration_seconds` | histogram | `result` (`success`, `error`) | How long it takes to apply a scorecard to the whole catalog |
| `scorecards_last_sweep_timestamp_seconds` | gauge | `scorecard` | When that was last done. It is done every hour, so alert when it is older than three |

## Development

```sh
make build   # bin/scorecards and bin/plugin.yml
make test
```
