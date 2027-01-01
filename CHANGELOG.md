# Changelog

What changed in each version of the plugins, the Go SDK and the examples. kigumi core has the same versions and [a changelog of its own](../kigumi/CHANGELOG.md). The website has [both changelogs on one page](https://kigumi.sadman.xyz/docs/changelog/).

**Before you upgrade,** read "Action needed" in every version after yours, in both. Until v0.1.0, any version can change config and contracts.

## v0.1.0-alpha.8 - 2027-01-01

### Action needed

- **scan-upload:** the new name of software-source-upload, as it also takes scans. Change the plugin's `name` and `run` in `kigumi.yml`, the address in your CI, and `software-source-upload` in your policies and token scopes. The SBOMs that were sent are not carried over: send them again. To keep everything as it is, change only `run` to `./scan-upload/bin/scan-upload` and leave the name. The metrics are named `scan_upload_*` either way, and have a new label, `type`.

### Added

- **dependencytrack:** a new plugin for OWASP Dependency-Track 4 and 5. Each service shows which components break your license and other policies, in the version that runs. The security plugin gets the vulnerabilities, and scorecards get facts such as `licenses.violations`. See [its README](dependencytrack/README.md).
- **Docs:** [How plugins connect](guides/contracts.md#each-plugins-contracts) also lists the contracts of each plugin.
- **end-of-life:** the tab **Teams** on the End of life page has how many services of each team are out of support, today or on a day you choose. Download it as CSV for an audit. The API has it at `/teams`.
- **Go SDK:** `core.Client.Mount` is where a plugin's pages are, for links to them. See [the SDK's docs](sdk/docs/running.md).
- **Go SDK:** `findings` tells which security problems a tool found, and `scanfile` reads the files of security scanners (CycloneDX and SARIF). See [the SDK's docs](sdk/docs/providing.md#findings).
- **Go SDK:** `running` finds which images each service runs, and `download` reads a public list when it changed. See [the SDK's docs](sdk/docs/providing.md#running).
- **Guides:** [Fix what matters first](guides/security.md) and [Scan your images](guides/scan-images.md).
- **notifications:** change a silence with **Edit**: when it ends, why, and what it mutes. `PUT /silences/{id}` does the same.
- **notifications:** **Silence again** makes a new silence from a past one.
- **notifications:** a silence can start later, and start and end at an exact time.
- **registry:** tells other plugins which digests belong to one image for several platforms.
- **scan-upload:** takes what your security scanners found in images, code and services, as CycloneDX or SARIF, from CI or uploaded by hand. Secrets and code that a file quotes are never kept. See [its README](scan-upload/README.md).
- **security:** a new plugin that tells which security problems to fix first in what each team runs, and by when. It puts together what all your scanners found, and offers it to scorecards as facts. A `RiskAcceptance` in the catalog says why a problem needs no fix, and until when. It has a page for all services, a card and a badge on each one, due dates in the calendar, notifications to teams, and a CSV download. See [its README](security/README.md).
- **sonarqube:** a new plugin for SonarQube Server and Cloud. Each service shows its code quality: the quality gate, test coverage, duplication and ratings. The security plugin gets the security problems and secrets in its code, and scorecards get facts such as `quality.gatePassed`. See [its README](sonarqube/README.md).
- **ui-shell:** `redraw.js` lets a plugin's page change what it shows while people [keep their place](ui-shell/docs/plugin-pages.md#draw-a-page-again).
- **ui-shell:** the user menu has a **User guide** under Help. It opens [Using kigumi](https://kigumi.sadman.xyz/docs/using-kigumi/), or your own guide with [`guide`](ui-shell/README.md#configuration). Guests have the menu too, with the help links.

### Changed

- **api-docs:** kigumi's own API docs moved from the sidebar to the user menu, as **API reference** under Help. The address is still `/api-docs`. To have them in the sidebar again, [give them a label there](api-docs/README.md#quick-start).
- **catalog:** an entity's badges are under its title, and each has the icon of what it is about, such as a shield for Security. A [tone](catalog/docs/entity-pages.md#entity-tones) can name its badge's with `icon`. They keep their distance when they wrap on a phone.
- **catalog:** entity, source and problem pages have breadcrumbs, such as Entities › receipts. `.k-crumbs` is the shared style, which Docs uses too.
- **catalog, ui-shell:** every badge's hover text says what it is about first, such as "Security: 1 problem to fix now" and "Kind: Component". A tone's badge takes it from `subject`.
- **deployments, workflows:** the words on their tabs' badges start with a capital, and "deploying" is now "In progress".
- **end-of-life:** the chart over time has a line for every status, not only "Out of support" and "Ending soon". Choose a status to see its line alone.
- **end-of-life:** the tabs **By software** and **By entity** are now **Software** and **Services**. Links to them still work.
- **Go SDK:** `authz` sends the calls of a question with more than 1,000 checks up to four at a time, so lists with many thousands of services answer faster.
- **notifications:** past silences are under **Past silences**, a page at a time, below those in force. In the API, `state`, `limit` and `offset` choose which to list.
- **notifications:** the notice about a silence shows the namespace of what it mutes, outside `default`, and Deliveries and Silences show the full name, such as `group:payments/dev`, under each group and person.
- **ui-shell:** **Events** in the user menu has an icon of its own, no longer the one of Scorecards.
- **ui-shell:** a picker shows the namespace of a chosen entity outside `default`, such as `Dev (payments/dev)`, so two with the same name can be told apart.
- **ui-shell:** administrators find other people's sessions on a page of their own, **User sessions** in the user menu. **Signed-in devices** in Settings now shows only your own.
- **ui-shell:** the Status page marks a plugin that works but reports a problem as **Needs attention**. Counts above the table show only the plugins of one status, and plugins with problems come first.

### Fixed

- **All plugins:** they stop when core is killed, on macOS too, so their records aren't locked when it starts again.
- **audit, ui-shell:** no button is outlined when an event's details open.
- **audit, ui-shell:** an event's details name the time zone of its time.
- **catalog:** a pop-up on an entity page is as small as before when you fold what you unfolded in it.
- **catalog:** the focus ring of a button at the edge of a card is no longer cut.
- **catalog:** two groups of kinds with the same colour are no longer reported as a problem on the Status page. There are six colours, so with more groups some have to share.
- **end-of-life:** choosing a tab no longer jumps to the top of the page, and the keyboard's focus stays on the tab.
- **end-of-life:** notifications and the days in the calendar had no link. They lead to the End of life page now.
- **scorecards:** choosing a tab no longer jumps to the top of the page, and the keyboard's focus stays on the tab.
- **scorecards:** notifications about a whole scorecard had no link. They lead to the Scorecards page now.
- **ui-shell:** the level or status chosen on Scorecards and End of life stays bright in the bars, and the others are dimmed. Pointing at another shows that one meanwhile.
- **ui-shell:** the keyboard's focus stays on a tab when the row is fitted to the page's width.
- **ui-shell:** choosing something in a menu gives the keyboard's focus back to the menu's button.
- **ui-shell:** the Events page is easy to read again. Each event is one line, and **Details** shows all of it. Before, one long subject squeezed the other columns and made the page scroll sideways.
- **ui-shell:** the sidebar no longer marks Home while you are on Events, Status or User sessions.
- **ui-shell:** the page behind a dialog no longer scrolls.
- **ui-shell:** the count on the bell and other top bar badges is readable in the dark theme. It was white on yellow.
- **ui-shell:** warnings are the same yellow in both themes, on badges, bars, charts and dots. In the light theme they looked red, like errors. Your own `styles` colour still wins.
- **workflows:** the **Jump to latest** button in a run's logs is readable in the dark theme.

## v0.1.0-alpha.7 - 2026-12-31

### Added

- **catalog:** plugins can add an item to an entity's **⋮** menu with `placement: menu`. See [Entity page extensions](catalog/docs/entity-extensions.md).
- **deployment-source-argocd:** what is live has its images.
- **deployment-source-workflows:** `spec.deployment.image` names the form field with the image, which then shows on the deployment.
- **end-of-life:** a new plugin that tells which services run software that is no longer supported, or soon won't be. It finds the software in the images' SBOMs. The dates are the public ones from endoflife.date, and your company's own from `SoftwareSupport` entities. A page, a card, a badge and a calendar layer show what ends when, and scorecards can use the days left. See [its README](end-of-life/README.md).
- **end-of-life:** teams get a notification 180, 90 and 30 days before support for a version they run ends, and when it has ended. `notify` changes the days or turns it off.
- **Go SDK:** `software`, `sbom` and `imageref` help a plugin tell what software runs. See [Provide a capability or a page](sdk/docs/providing.md#software).
- **Guides:** [End of life](guides/end-of-life.md) and [Turn on SBOMs](guides/sboms.md).
- **registry:** tells other plugins what software an image contains, from the SBOM its registry keeps. It also finds the digest of a tag. See [Software in images](registry/docs/software.md).
- **software-source-prometheus:** a new plugin that finds out which versions of databases, caches and clusters run, from the metrics you already have in Prometheus. The end-of-life plugin then tells for how long they are supported. PostgreSQL, MySQL, MariaDB, Redis, Valkey and Kubernetes are ready-made, and your own queries add others. See [its README](software-source-prometheus/README.md).
- **software-source-upload:** a new plugin that takes SBOMs from CI, or uploaded from an entity's page, for services without an image and images without an SBOM in their registry. See [its README](https://github.com/kigumi-platform/kigumi-plugins/blob/v0.1.0-alpha.7/software-source-upload/README.md).
- **ui-shell:** two parts for plugin pages. `bar.js` draws a bar of what makes up a whole, with parts people can click, and `chart.js` draws numbers that change from day to day. See [Plugin pages](ui-shell/docs/plugin-pages.md).

### Changed

- **catalog:** a click beside a plugin's dialog closes it, unless it has a form. A dialog is now as tall as its content.
- **scorecards:** what to do next reads "To reach Silver: Has docs", and "To be rated: …" for an entity that has no level yet. In the Scorecards card, long names of levels no longer make their box wider.

### Fixed

- **catalog:** forms in a plugin's dialog or framed tab can be submitted. Before, the button did nothing.

## v0.1.0-alpha.6 - 2026-12-30

### Added

- **catalog:** offers how many errors and warnings an entity has as facts, for scorecards. See [the facts](catalog/docs/reference.md#in-a-scorecard).
- **catalog:** shows badges beside an entity's kind, such as its scorecard level. You choose them with `entityPage.badges`. See [header badges](catalog/docs/entity-pages.md#header-badges).
- **deployments:** offers when an entity was last deployed, whether deployments fail, and whether what is live is healthy and in sync, as facts for scorecards. See [the facts](deployments/README.md#in-a-scorecard).
- **docs:** offers how many docs and pages an entity has, and how many links in them are broken, as facts for scorecards. See [the facts](docs/README.md#in-a-scorecard).
- **Go SDK:** the package `facts` lets a plugin offer facts about entities, such as when a service was last deployed. See [its guide](sdk/docs/providing.md#facts).
- **Go SDK:** the catalog client's `Outline` lists every entity of some kinds in short, to count and group them. Given the last answer, it only fetches a new one after a change.
- **Guides:** [Scorecards](guides/scorecards.md), from a first scorecard to facts of your own.
- **scorecards:** measures entities against scorecards you write as code, and keeps their results and history. See [how to start](scorecards/README.md).
- **scorecards:** shows an entity's level on each scorecard, and what to fix for the next one, on its page. The Scorecards page shows the levels of every system, domain and team, the goals, and what most entities still have to fix. See [where people see results](scorecards/README.md#where-people-see-results).
- **scorecards:** tells owners when something of theirs drops a level, and before a goal or an exemption is due. See [the notifications](scorecards/README.md#notifications).
- **scorecards:** pages follow changes as they happen, and other tools can hear of them with the event `scorecard.result.changed.v1`.
- **ui-shell:** the UI kit has bars, small tooltips, results, progress bars, number columns and named colours such as gold. See [the styles](ui-shell/docs/styles.md).
- **workflows:** offers when runs for an entity last started and succeeded, and whether the last one failed, as facts for scorecards. See [the facts](workflows/README.md#in-a-scorecard).

### Fixed

- **catalog:** a page of another plugin that lists entities for you no longer has all your permissions worked out again.
- **catalog:** the page behind a dialog no longer scrolls with it.
- **ui-shell:** the More menu of a row of tabs no longer moves out of line while the page's font loads.
- **ui-shell:** on a phone, a page's buttons go below its title when both don't fit, so the title no longer breaks inside a word.

### Security

- **All plugins:** update OpenTelemetry, which sends traces. A malformed header for the trace exporter could end up in the log, with the credentials in it.
- **diagram-d2:** update brotli, which could stop on malformed compressed data.

## v0.1.0-alpha.5 - 2026-12-29

### Action needed

- **Images:** tags start with `v`, as versions do everywhere else: `ghcr.io/kigumi-platform/kigumi-bundle:v0.1.0-alpha.5`. Change the tag where you name one. Older images keep their tags.

### Added

- **deployment-source-argocd:** shows Argo CD's applications on the Deployments tab: what is live, its health and history, and changes that are merged but not deployed yet. See [its guide](deployment-source-argocd/README.md).
- **Go SDK:** `catalog.Reconcile` runs a plugin's loop over the catalog, and tries again soon after a failure. See [its guide](sdk/docs/catalog.md#keep-in-step-with-the-catalog).

### Changed

- **deployments:** when a deploy tool is away, the tab names the tool instead of the plugin that connects it.
- **ui-shell:** the Status page shows core and the plugins apart, core with its version.

### Fixed

- **All plugins:** each reports the version it was released with. All of them said `0.1.0`.
- **workflow-dagu:** a run opens right after it is approved. For a moment the page could say there was no such run.
- **workflow-dagu, notifications:** the status of Workflows, schedules and notification policies shows within seconds of a start. After a busy start it could take a minute, and a workflow paused in that time wasn't reported.
- **workflows:** triggers read waiting events again after 5 seconds while the catalog starts, not after 30.

## v0.1.0-alpha.4 - 2026-12-28

### Added

- **Demo:** `make dev` runs the demo with `kigumi dev`.
- **Load test:** `make load` makes up a company of any size, has people use kigumi, and tells you which goals it met. See [its guide](examples/load/README.md).
- **ui-shell:** pages reload when a plugin you are changing comes back, and show what didn't build. This is only on with `kigumi dev`.

### Changed

- **catalog:** lists, search and filters are much faster with many entities and people. It keeps what each person can see, and drops it with the next request after a rule changes.

### Fixed

- **catalog:** a validator that was still starting is asked again after 5 seconds. Its problems could be missing until the next change of the catalog.
- **permission-rbac:** it reads the declared permissions again after a second when the first read fails. For up to 30 seconds, a permission didn't grant what it implies.
- **workflows:** no more warnings about event plugins that aren't installed.

## v0.1.0-alpha.3 - 2026-12-28

### Changed

- **Examples:** Compose, high availability and Kubernetes start from the published images, so you no longer have to build every plugin.
- **Images:** they also get the tag `latest`: the newest version, or the newest pre-release while there is nothing else.

### Fixed

- **Examples:** the Compose files have health checks of their own. Podman loses those of an image it pulls, so containers never showed as healthy.

## v0.1.0-alpha.2 - 2026-12-28

The first version with images: one for each plugin, and a bundle with core and every plugin.

### Fixed

- **Go SDK:** its tests find core's dashboards when the SDK comes from Go's module cache. This stopped the release of v0.1.0-alpha.1.

## v0.1.0-alpha.1 - 2026-12-28

The first public release, as Go modules only. Its images weren't published: use v0.1.0-alpha.2 or later.

### Added

- **Audit:** `audit`, with copies to S3, syslog and HTTP.
- **Docs:** `docs`, with pages from git or folders, search and diagrams. TechDocs sites work as they are.
- **Go SDK:** it does the common work of a plugin, for the ones you write.
- **Notifications and calendar:** `notifications`, `notify-email`, `notify-webhook` and `calendar`.
- **Repositories, registries and events:** `scm`, `registry` and `event-intake` start workflows from what happens in your tools.
- **Secrets:** `secrets` with `secret-store-vault` for Vault and OpenBao. They never show values.
- **Sign-in and access:** `auth-oidc`, `auth-basic`, `auth-guest`, `auth-token` for API tokens and service accounts, and `permission-rbac` for roles and policies.
- **Software catalog:** `catalog`, with sources for git, folders, calendars and the people who sign in. `catalog-defaults` and `catalog-validation` keep entities complete and correct. Backstage's `catalog-info.yaml` files work as they are.
- **User interface:** `ui-shell`, `picker-static`, and API docs for your services and for kigumi.
- **Workflows and deployments:** `workflows` with `workflow-dagu`, and `deployments` with `deployment-source-workflows`.
