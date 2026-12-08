# docs

Documentation for the kigumi [catalog](../catalog/README.md): the pages of Documentation entities, on a Docs page and on the entities they document. The pages stay where they are written, in a folder or a repository; a docs source serves them, such as [docs-source-fs](../docs-source-fs/README.md).

## Features

- A Docs page with every doc the user may read, featured docs first, then all of them, with filters by type, owner and documented entity.
- Search of every page of the docs the user may read, or of one doc, best match first, each result at the section it matches. English words match their other forms ("restarting" finds "restart"), a word with a typo finds what it was meant to be, and Japanese, Chinese and Korean text is searchable too.
- Pages in Markdown with navigation, breadcrumbs, "On this page" and the pages that link to each one. Code is highlighted; footnotes, definition lists, mkdocs admonitions (`!!! note`, `??? tip`) and GitHub alerts (`> [!NOTE]`) work.
- Diagrams in kigumi's colours, light or dark: Mermaid (```` ```mermaid ````) drawn in the reader's browser by a copy of Mermaid the plugin serves itself, and any language a `diagram.v1` plugin draws on the server, such as D2 with [diagram-d2](../diagram-d2/README.md). See [Diagrams](#diagrams).
- Each doc lists what it documents and the related docs: those that document any of the same entities.
- Each page's menu opens the doc in the catalog and, when its source has an `editUrl` (see [docs-source-git](../docs-source-git/README.md#edit-links) and [docs-source-fs](../docs-source-fs/README.md#configuration)), the page's file in your git host's editor; so does the Docs tab.
- Navigation from `mkdocs.yml` when there is one, so TechDocs sites work as they are; from the folders otherwise.
- A Docs tab on the entities a doc documents, and on their instances, where they run (a Docs tab on an Instance has the docs of what it is an instance of too): with one doc, its pages and navigation, moving between pages in the tab; with several, a card for each that opens it in the tab, and a switcher to move between them.
- A Pages tab on each Documentation entity, with the doc's own pages.
- The Docs tab only on entities with docs the user may read, unless the catalog's [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards) says to show it anyway.
- Links between docs and to catalog entities, shown only to users who may read what they point to.
- Pages are untrusted: raw HTML, scripts and images from other sites are left out, and broken links are listed.

## Quick start

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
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
| `entityTab.match` | no tab | Entities that get the Docs tab: an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not`, a list of matches of entities to leave out, such as `[{types: [library]}]` (needs a catalog that applies `not`; an older one gets no Docs tab). A `filter` (CEL) is refused: this plugin also decides for itself which entities have the tab, without the user's view of an entity that a filter reads. What only the catalog knows of an entity, `within`, `tiers` and `problems`, it is asked, as the plugin, so the tab and what this plugin answers on it agree whoever looks; while it cannot answer, such a match gives no tab. Documentation entities always get a Pages tab instead, with their own pages |
| `index.refresh` | `5m` | How often search looks for changed docs and indexes them again; a doc opened after it changed is indexed straight away. While the catalog has not read every source, such as after a restart, search looks every 10 seconds, says it is still indexing, and keeps the docs it lacks |

## Writing pages

- A folder's page is its `index.md` or `README.md`. A page's title is its first `#` heading, else its file name.
- Relative links work as on GitHub; `/` starts at the doc's folder. A link to another file the source serves, such as a config example, shows it as code, with a link to the file itself; a folder without a page lists what is in it.
- `doc:name`, `doc:namespace/name` and `doc:namespace/name/path.md#anchor` link to other docs.
- A relative link that leaves the doc's source, such as `../../other-repo/docs/x.md` to a repository checked out beside it, goes to the Documentation the entity's `spec.siblings` names for that path, as a `doc:` link does, so the same link works on GitHub and here; without a sibling for it, it leads nowhere. A reader who may not read that Documentation sees the link's text:

  ```yaml
  spec:
    source: fs:kigumi-plugins
    siblings:
      - path: ../kigumi          # from the source's folder
        doc: kigumi-system/kigumi
  ```
- Links that lead nowhere are listed on the doc's Problems page and on each page, including a `doc:` or sibling link to a page the other doc does not have, once search has read both. Once search has looked at every doc, the plugin's `LinksResolved` condition, on kigumi's Status page, says how many there are and in which docs; it is not part of being ready.
- `entity:kind:name` and `entity:kind:namespace/name` link to catalog entities. As in the catalog, the namespace is `default` unless given.
- With `mkdocs.yml`, pages are in its `docs_dir` (`docs` by default) and its `nav` is the navigation.

## Diagrams

A ```` ```mermaid ```` block is a diagram: flowcharts, sequence, class, state, entity-relationship, Gantt, pie, git, mind map, timeline and the rest of [Mermaid's](https://mermaid.js.org/intro/) diagrams.

- They are drawn in the reader's browser by Mermaid 12.2.0, which the plugin serves itself (`web/vendor`, MIT): pages call no other site. A page loads Mermaid only when it has a diagram, and only the parts its diagrams need.
- They take kigumi's colours, font and rounded cards, as the catalog's relation graph does, and are drawn again when the reader switches between light and dark.
- Mermaid runs with `securityLevel: strict`: labels are text, and click handlers and links in diagrams do nothing.
- A wide diagram scrolls; **Full size** shows it alone at its own size, and **Source** shows what it is drawn from. One that cannot be drawn shows why, with its source.
- The Docs tab on an entity cannot draw them (it is drawn by the catalog's page, which runs no plugin script): it shows a card that opens the page in Docs.
- Search finds the words in a diagram's source.

### Drawn on the server

A plugin that provides `diagram.v1` draws the languages it lists, such as [diagram-d2](../diagram-d2/README.md) for ```` ```d2 ````; with several, the first in `kigumi.yml` draws a language. No configuration: the plugin asks core which are installed, every 30 seconds, and draws pages again when that changes.

- Each diagram is an image of this plugin's, `/docs/-/diagrams/<key>.svg`, its key a hash of its source. It is drawn on first view, once for light pages and once for dark ones, and kept (up to 64 MiB, the least recently viewed dropped first); a changed source is a new image.
- It shows in the Docs tab too, in the page's theme. **Source** and **Full size** work as for Mermaid.
- One that cannot be drawn is an image saying why. One whose provider is busy or gone is tried again 15 seconds later.
- A provider that lists `mermaid`, such as one in front of your own Kroki, draws Mermaid too, so it shows in the Docs tab; without one, the browser draws it.
- The SVG is served as an image with a sandboxing Content-Security-Policy: it cannot run scripts or reach other sites.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="docs"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `docs_source_requests_total` | counter | `provider`, `op` (`tree`, `file`), `result` | Asks of a docs-source.v1 provider, for pages and for search: `ok`, `unchanged` (a tree the source said is as it was), `source_not_found`, `source_unreachable`, `source_unavailable`, `capability_not_found` (the provider is gone) or `error` |
| `docs_source_request_duration_seconds` | histogram | `provider`, `op` | How long a docs source takes to answer |
| `docs_index_runs_total` | counter | `result` (`indexed`, `unchanged`, `error`) | Docs looked at for search, each `index.refresh` (5 minutes by default) |
| `docs_index` | gauge | `what` (`docs`, `bytes`, `full`) | The search index now: docs searchable, its size of at most 256 MiB, and docs left out because it is full |
| `docs_search_duration_seconds` | histogram | | How long a search takes, permission checks not included |
| `docs_search_results` | histogram | | How many pages a search finds |

## Development

```sh
make build
make test
```
