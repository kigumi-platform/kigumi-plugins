# end-of-life

Tells which services run software that is no longer supported, or soon won't be. The dates are public ones, and your company's own where you set them.

The public dates come from [endoflife.date](https://endoflife.date), which has them for hundreds of languages, databases, frameworks and operating systems. Nobody types in versions: they are read from the images your services run, and from the metrics of your databases and clusters.

## Quick start

Add the plugin, and tell the catalog about its kind:

```yaml
plugins:
  - name: catalog
    config:
      extraKindSchemas: [../end-of-life/schemas]   # SoftwareSupport
  - name: end-of-life
    run: ./end-of-life/bin/end-of-life
    requires: [catalog.v1]
    config:
      globalNamespaces: [kigumi-system]   # only the platform's owners write here
```

It then downloads the public dates and looks for newer ones once a day.

To find out what your services run, it needs these two:

- **One that knows deployments,** such as [deployment-source-argocd](../deployment-source-argocd/README.md) or [deployment-source-workflows](../deployment-source-workflows/README.md).
- **[registry](../registry/README.md),** set up to read your container registries. It reads the images' [SBOMs](../registry/docs/software.md).

For databases and clusters that have no image, add [software-source-prometheus](../software-source-prometheus/README.md). It finds their versions in your metrics. For anything else without an image, CI can send an SBOM to [scan-upload](../scan-upload/README.md).

The guide [End of life](../guides/end-of-life.md) goes on from here: your own dates, a scorecard, and moving teams off old software.

### What it may read

The plugin works as itself, `plugin:default/end-of-life`. With [permission-rbac](../permission-rbac/README.md), grant it:

| Permission | On | For |
|---|---|---|
| `catalog.entity.read` | Components, Instances, Resources, Repositories, Environments, Groups and SoftwareSupports | What there is, whom to notify, and your own dates |
| `deployment-source.history.read` | Components, Instances and Resources | Which images run |
| `registry.tag.read` | Repositories | The newest image of what was never deployed |
| `registry.image.read` | | The digest of an image's tag |
| `software-source.image.read` | | What an image contains |
| `software-source.software.read` | Components, Instances and Resources | The versions their metrics have |

People see what they can read in the catalog. The pages count, list and name nothing else.

The full list of what is inside an image tells more than its support dates do. So it takes a permission of its own: grant people `software-source.software.read` on the entities they work on.

The demo's [`plugins.yaml`](../examples/demo/policies/plugins.yaml) has these as policies.

## Your company's own dates

The vendor's date isn't always yours. Say you still have services on PHP 7, which ended in 2022, and allow it until the end of the year. Write a `SoftwareSupport`:

```yaml
apiVersion: endoflife.kigumi/v1
kind: SoftwareSupport
metadata:
  name: php
  namespace: kigumi-system
spec:
  owner: admins
  software: php
  versions:
    - version: "7"
      supportedUntil: "2026-12-31"
      reason: The last services on PHP 7 move to 8.4 this year.
      link: https://wiki.example.com/php-8
      replacedBy: "8.4"
```

A service on PHP 7.4.33 is now supported until 31 December. The public dates count for every other version of PHP, so you write down only what differs.

- **A version is also all below it.** `7` is 7.4 and 7.4.33 too. With both `7` and `7.4`, the most exact one counts.
- **The date can be earlier** than the vendor's, for software you want to leave sooner.
- **One entity for each software,** with all its versions. A second one for the same software is an error.

### Your own software

Software without public dates needs a `match`, so it is found:

```yaml
apiVersion: endoflife.kigumi/v1
kind: SoftwareSupport
metadata:
  name: ledger-engine
  namespace: kigumi-system
spec:
  owner: admins
  software: ledger-engine
  title: Ledger engine
  category: framework
  match:
    packages: ["pkg:maven/com.example.ledger/*"]
  versions:
    - version: "3"
      supportedUntil: "2027-03-31"
      reason: Version 4 has the new posting rules.
```

[`examples/softwaresupport.yaml`](examples/softwaresupport.yaml) has more.

### SoftwareSupport

| Field | Description |
|---|---|
| `spec.owner` | Who answers for these dates, a group or a user. Required. |
| `spec.software` | The software's short name, as in its address on endoflife.date, such as `php`. For your own, any name. Required. |
| `spec.title` | What people see. Software with public dates has a title already. |
| `spec.category` | `os`, `language`, `framework`, `database`, `server`, `application` or `service`. Software with public dates has one already, others are an `application`. |
| `spec.match` | How to find it, when kigumi doesn't by itself. |
| `spec.match.packages` | Package URLs without a version, as SBOMs have them. `*` stands for anything. |
| `spec.match.images` | Images with their registry and without a tag. The version is the image's tag. |
| `spec.versions` | The versions you have a date for. |
| `spec.versions[].version` | A version, and all below it. |
| `spec.versions[].supportedUntil` | The last day it is supported. |
| `spec.versions[].reason` | Why, for whoever has to act on it. |
| `spec.versions[].link` | A page with more, such as a migration guide. |
| `spec.versions[].replacedBy` | The version to move to. Without it, the newest supported one is suggested. |
| `spec.counts` | `false` to only list the software, `true` when its category doesn't count. |
| `spec.reason` | Why it doesn't count. Required with `counts: false`. |

It applies in a [global namespace](#configuration) only. Mistakes show in `kigumi catalog validate`, so CI finds them before the change is merged. It also tells how many services the change would make supported or not. An unknown name or version is a warning, since the public dates can be behind.

## What counts as running

**A version from metrics** always counts, as it is what runs now.

**Of the images,** it is the first of these that is known:

1. **The images of its live deployment,** sidecars too.
2. **The image tagged with the deployed version,** when the deploy tool names no images. It looks in the entity's `Repository` of type `oci`.
3. **The newest image in its Repository,** when no deployment is known. It isn't known to run.

A component is as good as the worst of what its instances run. Entities with the lifecycle `archived` are left out.

A tag can be moved to another image. So its digest is looked up when a deployment is first seen, and kept while that deployment is live.

For an image, a list its registry has comes before one that [somebody sent](../scan-upload/README.md#how-far-to-trust-it). The entity's page names who sent one.

When a source doesn't answer, what was known stays for [`maxAgeDays`](#configuration). After that it is not known. It never becomes "ended" or "supported" because something is down.

### How fast a change shows

| Change | It shows |
|---|---|
| A deployment, an image push, a new SBOM, a changed entity or `SoftwareSupport` | In a few seconds |
| A database is upgraded, as its metrics tell | Within 10 minutes |
| A last day passes | At midnight UTC |
| New public dates | Within a day |
| Something no event told of | Within 8 hours |

## What is found in an image

The plugin reads the image's [SBOM](../registry/docs/software.md) and picks out what has a support date:

- **The operating system,** such as Debian 12.
- **What was installed besides it,** such as Node.js, PHP or PostgreSQL from the vendor.
- **The image itself,** when it is a well-known one and its SBOM doesn't tell the version.

A package of the operating system follows the operating system's date. Debian 12 still fixes its own Python when Python's makers have stopped.

Some software is listed and doesn't count, such as a small helper program built with an old Go. [`count`](#configuration) has the categories that do.

## What people see

### On an entity's page

The card **End of life** has what ends first, where it runs and which version to move to. **See all software** opens the rest: what doesn't count and why, the images, and everything inside them for those who have [the permission](#what-it-may-read).

A badge beside the entity's kind tells when something is out of support or ends soon. Its hover text names the most urgent, and how many more there are. Place both with their names, `end-of-life/summary` and `end-of-life/support`:

```yaml
# the catalog plugin's config
entityPage:
  badges: [end-of-life/support]
  layouts:
    - name: services
      match: { kinds: [component], types: [service] }
      cards:
        - catalog/metadata
        - end-of-life/summary
```

[Entity pages](../catalog/docs/entity-pages.md) has more on layouts.

### The End of life page

The page has everything a person can read, most urgent first. Filter it by team, by what the entities are part of, or by environment.

| Tab | What it lists |
|---|---|
| **Software** | Each version, with how many services and which teams run it |
| **Services** | Each component and resource with its software. With an environment chosen, its instances there |
| **Not known** | What has no result, and why |
| **Allowed longer** | What your company supports for longer than its vendor does |
| **Teams** | How many services of each team have each status, today or on a day you choose |

**Over time** has how many services had each status on each of the last 90 days. Choose a status above it to see its line alone. It starts on the day you add the plugin. A service's team and system are those of today.

**Download CSV** has every row of the tab you are on, with the same filters. On **Teams** it is a report by team, for example for an audit.

### In the calendar

With the [calendar](../calendar/README.md) plugin, the layer **End of support** has the last day of each version you run. People turn it on themselves.

## Notifications

With a plugin that sends notifications, such as [notifications](../notifications/README.md), teams hear about the software they run:

| Topic | When |
|---|---|
| `support-ending` | 180, 90 and 30 days before a version's last day |
| `support-ended` | A version isn't supported any more, or a team starts to run one that isn't |

- **One for each team and version,** with the services that run it. It isn't sent again when another service of the team runs the same version.
- **At most one a day for each topic.** When you add the plugin, a team gets one notification with everything, not one for each service.
- **Only what counts.** What a `SoftwareSupport` allows for longer is told by your company's date.
- **Not known isn't told.** The page's tab **Not known** has it.

[`notify`](#configuration) changes the days or turns them off. Each person chooses their topics in their settings.

## In a scorecard

[Scorecards](../scorecards/README.md) can use these facts of components, instances and resources:

| Fact | Type | Meaning |
|---|---|---|
| `facts.endOfLife.daysLeft` | number | For how many days all of its software is still supported, by your company's dates where there are any. Below 0 once support has ended |
| `facts.endOfLife.osDaysLeft` | number | The same for its operating systems |
| `facts.endOfLife.runtimeDaysLeft` | number | The same for its languages and runtimes, such as Java and Node.js |
| `facts.endOfLife.databaseDaysLeft` | number | The same for the databases it runs |
| `facts.endOfLife.vendorDaysLeft` | number | As `daysLeft`, by the vendors' dates only |
| `facts.endOfLife.ended` | strings | What isn't supported any more, such as `PHP 7.4` |
| `facts.endOfLife.softwareKnown` | boolean | Whether it is known what all of it contains |

A number is `null` when no end is announced, or when there is no such software. So check for both:

```yaml
expression: facts.endOfLife.daysLeft == null || facts.endOfLife.daysLeft > 90
```

When a part isn't known, the numbers are unknown too, and so is the check. There is one exception: software that has ended is always told.

[`examples/scorecard.yaml`](examples/scorecard.yaml) ranks services S, A, B or C by the days they have left, and F when something has ended. Change the days and names to your company's.

## Where the public dates come from

`dates.source` is one of:

| Source | Use it when |
|---|---|
| `url` | kigumi can reach the internet, or a mirror of yours. This is the default. |
| `file` | It can't. Another job puts the file there, and a change is noticed within minutes. |
| `off` | Only your own dates should count. |

The request says nothing about you: it has no names, no software and no address of yours besides the one it comes from.

The last good dates stay in use when the source is away. Newer ones are refused when more than a tenth of the software is missing from them. After a week without an answer, the health condition `DatesCurrent` warns with the reason.

endoflife.date is run by volunteers. When a date is wrong, [fix it there](https://endoflife.date/contribute) for everyone. Until then, a `SoftwareSupport` has the right one for you.

## Configuration

| Key | Default | Description |
|---|---|---|
| `globalNamespaces` | none | Namespaces whose SoftwareSupports apply, such as `kigumi-system`. Let only the people who run kigumi write there. `default` is refused: anyone can add entities there. |
| `soonDays` | `90` | How many days before its last day software is shown as ending soon. |
| `maxAgeDays` | `30` | For how many days what a service runs counts as known when its deployments can't be read any more. |
| `notify.days` | `[180, 90, 30]` | How many days before a version's last day its teams [are told](#notifications). `[]` for not at all. |
| `notify.ended` | `true` | Whether they are told of a version that isn't supported any more. |
| `dates.source` | `url` | Where the public dates come from: `url`, `file` or `off`. |
| `dates.url.address` | `https://endoflife.date/api/v1/products/full` | Where to download them, over HTTPS. |
| `dates.url.caFile` | none | A PEM file with your own certificate authority, for a mirror. |
| `dates.file.path` | none | The file, with what the address above answers. Required for the source `file`. |
| `count.categories` | `[os, language, framework, database, server]` | The categories that count for a service. |
| `count.ignore` | `[]` | Software that doesn't count, by its short name, such as `openssl`. A `SoftwareSupport` with `counts: false` does the same, with a reason. |

## Records and replicas

The plugin keeps in its [database](../../kigumi/docs/configuration/database.md):

- the last public dates,
- which images each entity runs, and the versions its metrics have,
- the software with dates in each image, until nobody has run the image for 30 days,
- the days on which an entity's result changed, for 400 days,
- which team was told of which version.

If you lose it, all of it is read again, except the days behind **Over time**. Teams are then told again. Look after it with `end-of-life db`.

Of several replicas, one downloads the dates and asks the other plugins. All of them answer.

While the results are behind, the health condition `ResultsCurrent` has the reason.

## Metrics

The plugin serves its metrics to core, which adds them to `/_kigumi/metrics` with `plugin="end-of-life"`. It also serves [the SDK's](../sdk/README.md#the-sdks-metrics).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `end_of_life_date_reads_total` | counter | `result` (`new`, `unchanged`, `refused`, `error`) | Reads of the public dates from their source. `refused` ones look incomplete |
| `end_of_life_dates_checked_timestamp_seconds` | gauge | | When the source last answered that these dates are the newest |
| `end_of_life_dates_software` | gauge | | Kinds of software the public dates have |
| `end_of_life_software_supports` | gauge | `state` (`applied`, `invalid`) | SoftwareSupports in the catalog. An `invalid` one is not applied until it is fixed |
| `end_of_life_validations_total` | counter | `mode` (`load`, `check`) | Requests to check SoftwareSupports: `load` as the catalog loads, `check` for a change before it is merged |
| `end_of_life_problems_total` | counter | `mode`, `severity` (`error`, `warning`) | Problems found |
| `end_of_life_entities` | gauge | `state` (`supported`, `securityOnly`, `endingSoon`, `ended`, `noEndAnnounced`, `unknown`) | Components and resources by their worst software. Only on the replica that does the work |
| `end_of_life_images` | gauge | `known` (`true`, `false`) | Images that run, by whether their software is known. Only on the replica that does the work |
| `end_of_life_entity_looks_total` | counter | `result` (`deployed`, `newest`, `none`, `error`) | Looks at which images an entity runs. `newest` is an image not known to run |
| `end_of_life_image_reads_total` | counter | `result` | Times a plugin was asked what an image contains: `ok`, or [why not](../registry/docs/software.md#why-software-is-missing) |
| `end_of_life_waiting` | gauge | `what` (`entities`, `images`) | What is due and has to wait its turn |
| `end_of_life_notifications_total` | counter | `topic`, `result` (`sent`, `refused`, `failed`, `not_installed`) | Notifications to teams. A `failed` one is tried again |

## Development

```sh
make build   # bin/end-of-life and bin/plugin.yml
make test
```

[`rules.yaml`](rules.yaml) has what the public dates don't tell about packages and images. Each entry has an example that a test checks, and [`testdata/want.json`](testdata/README.md) has what is found in real images.

## Credits

The dates are the work of [endoflife.date](https://endoflife.date) and its contributors, under the MIT License.
