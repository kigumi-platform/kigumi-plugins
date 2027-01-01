### Added

- **security:** a new plugin that tells which security problems to fix first in what each team runs, and by when. It puts together what all your scanners found, and offers it to scorecards as facts. A `RiskAcceptance` in the catalog says why a problem needs no fix, and until when. It has a page for all services, a card and a badge on each one, due dates in the calendar, notifications to teams, and a CSV download. See [its README](../security/README.md).
- **Guides:** [Fix what matters first](../guides/security.md) and [Scan your images](../guides/scan-images.md).
- **Go SDK:** `running` finds which images each service runs, and `download` reads a public list when it changed. See [the SDK's docs](../sdk/docs/providing.md#running).
