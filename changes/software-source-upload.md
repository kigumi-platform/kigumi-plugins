### Added

- **software-source-upload:** a new plugin that takes SBOMs from CI, or uploaded from an entity's page, for services without an image and images without an SBOM in their registry. See [its README](../software-source-upload/README.md).
- **end-of-life:** teams get a notification 180, 90 and 30 days before support for a version they run ends, and when it has ended. `notify` changes the days or turns it off.
- **Guides:** [End of life](../guides/end-of-life.md) and [Turn on SBOMs](../guides/sboms.md).
- **catalog:** plugins can add an item to an entity's **⋮** menu with `placement: menu`. See [Entity page extensions](../catalog/docs/entity-extensions.md).

### Changed

- **catalog:** a click beside a plugin's dialog closes it, unless it has a form. A dialog is now as tall as its content.

### Fixed

- **catalog:** forms in a plugin's dialog or framed tab can be submitted. Before, the button did nothing.
