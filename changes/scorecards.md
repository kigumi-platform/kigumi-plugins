### Added

- **catalog:** offers how many errors and warnings an entity has as facts, for scorecards. See [the facts](../catalog/docs/reference.md#in-a-scorecard).
- **catalog:** shows badges beside an entity's kind, such as its scorecard level. You choose them with `entityPage.badges`. See [header badges](../catalog/docs/entity-pages.md#header-badges).
- **deployments:** offers when an entity was last deployed, whether deployments fail, and whether what is live is healthy and in sync, as facts for scorecards. See [the facts](../deployments/README.md#in-a-scorecard).
- **docs:** offers how many docs and pages an entity has, and how many links in them are broken, as facts for scorecards. See [the facts](../docs/README.md#in-a-scorecard).
- **scorecards:** measures entities against scorecards you write as code, and keeps their results and history. See [how to start](../scorecards/README.md).
- **scorecards:** shows an entity's level on each scorecard, and what to fix for the next one, on its page. The Scorecards page shows the levels of every system, domain and team, the goals, and what most entities still have to fix. See [where people see results](../scorecards/README.md#where-people-see-results).
- **scorecards:** tells owners when something of theirs drops a level, and before a goal or an exemption is due. See [the notifications](../scorecards/README.md#notifications).
- **scorecards:** pages follow changes as they happen, and other tools can hear of them with the event `scorecard.result.changed.v1`.
- **Guides:** [Scorecards](../guides/scorecards.md), from a first scorecard to facts of your own.
- **ui-shell:** the UI kit has bars, small tooltips, results, progress bars, number columns and named colours such as gold. See [the styles](../ui-shell/docs/styles.md).
- **workflows:** offers when runs for an entity last started and succeeded, and whether the last one failed, as facts for scorecards. See [the facts](../workflows/README.md#in-a-scorecard).
- **Go SDK:** the package `facts` lets a plugin offer facts about entities, such as when a service was last deployed. See [its guide](../sdk/docs/providing.md#facts).
- **Go SDK:** the catalog client's `Outline` lists every entity of some kinds in short, to count and group them. Given the last answer, it only fetches a new one after a change.

### Fixed

- **catalog:** a page of another plugin that lists entities for you no longer has all your permissions worked out again.
- **catalog:** the page behind a dialog no longer scrolls with it.
- **ui-shell:** the More menu of a row of tabs no longer moves out of line while the page's font loads.
- **ui-shell:** on a phone, a page's buttons go below its title when both don't fit, so the title no longer breaks inside a word.
