### Changed

- **catalog:** an entity's badges are under its title, and each has the icon of what it is about, such as a shield for Security. A [tone](../catalog/docs/entity-pages.md#entity-tones) can name its badge's with `icon`. They keep their distance when they wrap on a phone.
- **catalog, ui-shell:** every badge's hover text says what it is about first, such as "Security: 1 problem to fix now" and "Kind: Component". A tone's badge takes it from `subject`.
- **deployments, workflows:** the words on their tabs' badges start with a capital, and "deploying" is now "In progress".
- **catalog:** entity, source and problem pages have breadcrumbs, such as Entities › receipts. `.k-crumbs` is the shared style, which Docs uses too.
