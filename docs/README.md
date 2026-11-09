# docs

Documentation for the kigumi [catalog](../catalog/README.md): the pages of Documentation entities, on a Docs page and on the entities they document. The pages stay where they are written, in a folder or a repository; a docs source serves them, such as [docs-source-fs](../docs-source-fs/README.md).

## Features

- A Docs page with every doc the user may read, featured docs first, then all of them, with filters by type, owner and documented entity.
- Search of every page of the docs the user may read, or of one doc, best match first, each result at the section it matches. English words match their other forms ("restarting" finds "restart"), a word with a typo finds what it was meant to be, and Japanese, Chinese and Korean text is searchable too.
- Pages in Markdown with navigation, breadcrumbs, "On this page" and the pages that link to each one. Code is highlighted; footnotes, definition lists, mkdocs admonitions (`!!! note`, `??? tip`) and GitHub alerts (`> [!NOTE]`) work.
- Each doc lists what it documents and the related docs: those that document any of the same entities.
- Each page's menu opens the doc in the catalog and, when its source has an `editUrl` (see [docs-source-git](../docs-source-git/README.md#edit-links) and [docs-source-fs](../docs-source-fs/README.md#configuration)), the page's file in your git host's editor; so does the Docs tab.
- Navigation from `mkdocs.yml` when there is one, so TechDocs sites work as they are; from the folders otherwise.
- A Docs tab on the entities a doc documents: with one doc, its pages and navigation, moving between pages in the tab; with several, a card for each that opens it in the tab, and a switcher to move between them.
- A Pages tab on each Documentation entity, with the doc's own pages.
- The Docs tab only on entities with docs the user may read, unless the catalog's [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards) says to show it anyway.
- Links between docs and to catalog entities, shown only to users who may read what they point to.
- Pages are untrusted: raw HTML, scripts and images from other sites are left out, and broken links are listed.

## Quick start

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
  - name: docs
    run: ./kigumi-plugins/docs/bin/docs
    config:
      featured:
        namespaces: [kigumi-system]
      entityTab:
        match: {kinds: [Component, System]}
  - name: docs-source-fs
    run: ./kigumi-plugins/docs-source-fs/bin/docs-source-fs
    config:
      roots:
        handbook: /srv/handbook
```

Then add a Documentation entity to the catalog:

```yaml
apiVersion: kigumi/v1
kind: Documentation
metadata:
  name: receipts-runbook
  title: Receipts runbook
spec:
  type: runbook
  owner: team-payments
  source: fs:handbook/receipts
  documents: [receipts]
```

Users who may read the entity may read its pages.

## Configuration

| Key | Default | Description |
|---|---|---|
| `featured.namespaces` | none | Namespaces whose docs come first on the Docs page, such as your platform's own |
| `entityTab.match` | no tab | Entities that get the Docs tab: `kinds`, `types`, `annotations`, and `not`, a list of matches of entities to leave out, such as `[{types: [library]}]` (needs a catalog that applies `not`; an older one gets no Docs tab). Documentation entities always get a Pages tab instead, with their own pages |
| `index.refresh` | `5m` | How often search looks for changed docs and indexes them again; a doc opened after it changed is indexed straight away |

## Writing pages

- A folder's page is its `index.md` or `README.md`. A page's title is its first `#` heading, else its file name.
- Relative links work as on GitHub; `/` starts at the doc's folder. A link to another file the source serves, such as a config example, shows it as code, with a link to the file itself; a folder without a page lists what is in it.
- `doc:name`, `doc:namespace/name` and `doc:namespace/name/path.md#anchor` link to other docs.
- `entity:kind:name` and `entity:kind:namespace/name` link to catalog entities. As in the catalog, the namespace is `default` unless given.
- With `mkdocs.yml`, pages are in its `docs_dir` (`docs` by default) and its `nav` is the navigation.

## Development

```sh
make build
make test
```
