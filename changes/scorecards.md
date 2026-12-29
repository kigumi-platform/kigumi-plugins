### Added

- **catalog:** offers how many errors and warnings an entity has as facts, for scorecards. See [the facts](../catalog/docs/reference.md#in-a-scorecard).
- **deployments:** offers when an entity was last deployed, whether deployments fail, and whether what is live is healthy and in sync, as facts for scorecards. See [the facts](../deployments/README.md#in-a-scorecard).
- **docs:** offers how many docs and pages an entity has, and how many links in them are broken, as facts for scorecards. See [the facts](../docs/README.md#in-a-scorecard).
- **scorecards:** measures entities against scorecards you write as code, and keeps their results and history. See [how to start](../scorecards/README.md).
- **workflows:** offers when runs for an entity last started and succeeded, and whether the last one failed, as facts for scorecards. See [the facts](../workflows/README.md#in-a-scorecard).
- **Go SDK:** the package `facts` lets a plugin offer facts about entities, such as when a service was last deployed. See [its guide](../sdk/docs/providing.md#facts).
