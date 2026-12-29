# docs

Shows your Markdown docs in kigumi, on a Docs page and on the [catalog](../catalog/README.md) entities they are about.

The pages stay where you write them. A docs source reads them: [docs-source-git](../docs-source-git/README.md) from repositories, or [docs-source-fs](../docs-source-fs/README.md) from folders on kigumi's host.

## Features

- **A Docs page** with every doc the user can read, with filters by type, owner and what it is about.
- **Search** in all docs or in one. Each result opens at the right section. It finds other forms of English words, words with a typo, and Japanese, Chinese and Korean text.
- **A Docs tab** on each entity a doc is about, and on its instances.
- **Markdown** with highlighted code and a copy button on it, footnotes, definition lists, admonitions (`!!! note`, `??? tip`) and GitHub alerts (`> [!NOTE]`).
- **[Diagrams](#diagrams)** in Mermaid, D2 and other languages, for the light and the dark theme.
- **Navigation** from `mkdocs.yml`, so TechDocs sites work as they are, or else from the folders.
- **Links** between docs and to entities, the pages that link to each page, and related docs.
- **Edit links** to the page's file in your git host, when the source has an `editUrl` ([git](../docs-source-git/README.md#edit-links), [folders](../docs-source-fs/README.md#configuration)).
- **Safe pages:** raw HTML, scripts and images from other sites are left out.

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

Everyone who can read the entity can read its pages.

## Where docs show

| Where | What |
|---|---|
| The Docs page | Featured docs first, then all of them. |
| The **Docs** tab of an entity a doc is about | One doc opens in the tab, with its navigation. For several, there is a card for each, and a way to switch. |
| The **Docs** tab of an Instance | The same, and the docs of what it is an instance of. |
| The **Pages** tab of a Documentation entity | The doc's own pages. |

An entity without docs that the user can read has no Docs tab. To show it anyway, set [`empty`](../catalog/docs/entity-pages.md#empty-tabs-and-cards) in the catalog.

## In a scorecard

A [scorecard](../scorecards/README.md) can ask what docs a domain, system, component, resource, API or repository has:

| Fact | Value |
|---|---|
| `facts.docs.count` | How many docs are about it |
| `facts.docs.pages` | How many pages they have together |
| `facts.docs.brokenLinks` | How many of their links lead to no page |

This check passes when there is a doc and all its links work:

```yaml
expression: facts.docs.count > 0 && facts.docs.brokenLinks == 0
```

- **They are counted when search looks at the docs,** so they change [as fast as search does](#when-search-finds-changes).
- **When a doc can't be read,** only `facts.docs.count` is new. The others keep their last value until it is too old.
- **The plugin counts the docs it can read itself.** With policies, let it read every Documentation entity. Everyone who can read an entity can see its numbers in scorecards.

## Configuration

| Key | Default | Description |
|---|---|---|
| `featured.namespaces` | none | Namespaces whose docs come first on the Docs page, such as your platform's own |
| `entityTab.match` | no tab | The entities that get a Docs tab, as [below](#choose-the-entities-with-a-docs-tab) |
| `index.refresh` | `5m` | How often search looks for changed docs |
| `index.maxSize` | `256MB` | [Memory](#memory) the search index may take. Docs past it aren't searchable |
| `pages.maxSize` | `256MB` | [Memory](#memory) the rendered docs may take |

### Choose the entities with a Docs tab

`entityTab.match` is an [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors). This gives every component a tab, except libraries:

```yaml
entityTab:
  match:
    kinds: [Component]
    not: [{types: [library]}]
```

- **`filter` is refused.** The plugin also decides about the tab itself, without the user's view of an entity that a filter reads.
- **`within`, `tiers` and `problems`** are asked of the catalog. While it doesn't answer, such a match gives no tab.
- **`not`** needs a catalog that has it. With an older one, there is no Docs tab.

### When search finds changes

Search finds a changed page after `index.refresh`, or at once when someone opens the doc. After a restart, it can take a little longer: until the catalog has read all its sources, search looks every 10 seconds and shows that it is still indexing. It keeps the docs that are missing so far.

### Memory

The plugin keeps two things in memory. It makes both from the docs' sources, so there is nothing to back up.

- **Rendered docs** make pages open fast. When they reach `pages.maxSize`, the docs nobody has opened for longest are dropped. They are rendered again when someone opens them, which takes a moment. A doc larger than the limit still opens.
- **The search index** covers every doc. When it reaches `index.maxSize`, further docs aren't searchable. `docs_index{what="full"}` counts them.

Sizes are in `MB` or `GB`, at least `1MB`. With the defaults, give the plugin's container about 1 GB. [How much memory kigumi needs](../../kigumi/docs/operations/sizing.md) has numbers for the other parts.

## Writing pages

- **A folder's page** is its `index.md` or `README.md`.
- **A page's title** is its first `#` heading, or else its file name.
- **With `mkdocs.yml`,** pages are in its `docs_dir` (`docs` by default), and its `nav` is the navigation.

### Links

| Write | To link to |
|---|---|
| `../guide.md` | Another page, as on GitHub |
| `/guide.md` | A page from the doc's own folder |
| `doc:name`, `doc:namespace/name` | Another doc |
| `doc:namespace/name/path.md#anchor` | A page of another doc |
| `entity:kind:name`, `entity:kind:namespace/name` | A catalog entity |

Without a namespace, it is `default`. People who can't read what a link points to see only its text.

- **Other files,** such as a config example, show as code, with a link to the file itself.
- **A folder without a page** lists what is in it.

### Links to a repository beside yours

A link such as `../../kigumi/docs/x.md` works on GitHub, but leaves your doc. Name the doc it belongs to in `siblings`, and it works in kigumi too:

```yaml
spec:
  source: fs:kigumi-plugins
  siblings:
    - path: ../kigumi          # from the source's folder
      doc: kigumi-system/kigumi
```

Without one, such a link leads nowhere.

### Broken links

Links that lead nowhere show on the page, and on the doc's Problems page. This includes links to a page that another doc doesn't have, once search has read both docs.

When search has read all docs, the plugin's `LinksResolved` condition, on the Status page, shows how many there are and in which docs. It doesn't change whether the plugin is ready.

## Diagrams

### Mermaid

Write a ```` ```mermaid ```` block for any of [Mermaid's diagrams](https://mermaid.js.org/intro/), such as flowcharts, sequence, class, state and Gantt. It takes kigumi's colours, and follows the theme.

- **A diagram a little too wide** shrinks to fit the page. A wider one scrolls.
- **Full size** shows a wide diagram alone. **Show source** in its menu shows its text, coloured as code. One with a mistake shows why.
- **Nothing is loaded from other sites.** The reader's browser draws it, with Mermaid 12.2.0 from this plugin (`web/vendor`, MIT). Only pages with a diagram load it.
- **Diagrams can't run anything.** Mermaid's `securityLevel` is `strict`: labels are text, and links and clicks do nothing.
- **In an entity's Docs tab,** a card opens the page in Docs instead. The tab can't run Mermaid.
- **Search** finds the words in a diagram.

### Copy or download a diagram

Point at a diagram for its buttons:

- **Copy image** puts it on the clipboard, to paste into a chat, a document or slides.
- **Download PNG** and **Download SVG** are in its menu. The SVG has its font inside, and drawing tools can open it.
- **Select text with diagrams in it,** and copy as usual. The diagrams are copied as pictures between the text, for apps that take pasted pictures.

Pictures are always in the light theme, so they are readable in any document. Browsers let a page copy images only over HTTPS or on `localhost`. Elsewhere **Copy image** downloads the PNG.

### Other languages

A plugin that provides `diagram.v1` draws other languages on the server, such as [diagram-d2](../diagram-d2/README.md) for ```` ```d2 ````. Install it, and it works within 30 seconds. You configure nothing. When several draw a language, the first one in kigumi.yml does.

- **They show in the Docs tab too.** So does Mermaid, when a plugin draws it on the server, such as one in front of your own Kroki.
- **Each is drawn once** for each theme, when someone first looks at it. Up to 64 MiB of drawings are kept, at `/docs/-/diagrams/<key>.svg`.
- **One with a mistake** is an image that tells why. When the plugin is busy or gone, it is tried again after 15 seconds.
- **They are images,** sent with a strict Content-Security-Policy. They can't run scripts or reach other sites.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="docs"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `docs_source_requests_total` | counter | `provider`, `op` (`tree`, `file`), `result` | Requests to a docs source, by [result](#results-of-a-docs-source) |
| `docs_source_request_duration_seconds` | histogram | `provider`, `op` | How long a docs source takes to answer |
| `docs_index_runs_total` | counter | `result` (`indexed`, `unchanged`, `error`) | Docs looked at for search, each `index.refresh` (5 minutes by default) |
| `docs_index` | gauge | `what` (`docs`, `bytes`, `full`) | The search index now: docs searchable, its size of at most `index.maxSize`, and docs left out because it is full |
| `docs_pages` | gauge | `what` (`docs`, `bytes`) | The rendered docs kept in memory: how many, and their size |
| `docs_search_duration_seconds` | histogram | | How long a search takes, permission checks not included |
| `docs_search_results` | histogram | | How many pages a search finds |

### Results of a docs source

| `result` | When |
|---|---|
| `ok` | It answered. |
| `unchanged` | It answered that nothing changed. |
| `source_not_found`, `source_unreachable`, `source_unavailable` | It couldn't read the doc's folder or repository. |
| `capability_not_found` | The docs source plugin is gone. |
| `error` | Anything else. |

## Development

```sh
make build
make test
```
