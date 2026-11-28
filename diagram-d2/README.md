# diagram-d2

Draws [D2](https://d2lang.com) diagrams for kigumi. With it installed, a ```` ```d2 ```` block in a [docs](../docs/README.md) page is a diagram, drawn on the server in kigumi's colours, in pages and in the Docs tab on entities.

## Features

- Provides `diagram.v1`: any plugin that shows diagrams can ask it for one, as SVG.
- kigumi's look: the kit's colours, Inter, rounded cards with a soft shadow, as in the catalog's relation graph; drawn once for light pages and once for dark ones. A diagram that sets its own `theme-id` or `theme-overrides` keeps them.
- Both of D2's layouts that run in-process: dagre (the default) and ELK, chosen in the diagram with `vars: {d2-config: {layout-engine: elk}}`.
- One program: D2 is a Go library, so there is nothing else to install (no Java, Node or browser).
- Safe with untrusted diagrams: each is drawn by a child process of its own with only `GOMEMLIMIT` in its environment, killed after `timeout`; imports (`...@file`) find nothing, so a diagram cannot read the host's files; at most half the CPUs draw at once. The SVG has no scripts; the docs plugin shows it as an image.

## Quick start

```yaml
plugins:
  - name: diagram-d2
    run: ./kigumi-plugins/diagram-d2/bin/diagram-d2
```

Then, in a page:

````markdown
```d2
api: Payments API
db: Receipts DB {shape: cylinder}
api -> db: writes
```
````

## Configuration

| Key | Default | Description |
|---|---|---|
| `timeout` | `15s` | The longest one diagram may take to draw, as a Go duration from `1s` to `5m`. A diagram that takes longer is not drawn, and its page says so |

No configuration is needed.

## How it draws

`diagram-d2 --render` reads a render request (`{"language", "source", "theme"}`) on stdin and writes the SVG to stdout, exiting 3 with the reason on stderr when the source cannot be drawn. The server runs it once per diagram; the docs plugin keeps what it draws, so a page's diagrams are drawn once per theme until they change.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="diagram-d2"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `diagram_d2_renders_total` | counter | `result` (`success`, `bad_source`, `timeout`, `too_large`, `failed`, `busy`) | Diagrams asked to be drawn: `timeout` was killed at `timeout`, `too_large` was over the SVG limit, `failed` crashed, `busy` waited for a slot until its deadline and was not drawn |
| `diagram_d2_render_duration_seconds` | histogram | `result` | How long drawing a diagram takes, in its own process; `busy` is not timed |
| `diagram_d2_render_slots` | gauge | | Diagrams that can be drawn at once: half the CPUs, at least one |
| `diagram_d2_render_slots_busy` | gauge | | Diagrams being drawn now; at `render_slots` for long, more ask than can be drawn |

## Development

```sh
make build
make test
```

Fonts: Inter 4.1 (SIL OFL, `fonts/LICENSE-Inter.txt`). D2 is MPL-2.0.
