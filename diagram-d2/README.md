# diagram-d2

Draws [D2](https://d2lang.com) diagrams in your [docs](../docs/README.md). A ```` ```d2 ```` block becomes a diagram, on pages and in the Docs tab of entities.

## Features

- **kigumi's look:** its colours, font and rounded cards, for the light and the dark theme. The page shows behind it. A diagram with its own `theme-id` or `theme-overrides` keeps its colours and background.
- **Two layouts:** dagre, which is the default, and ELK. Choose ELK in the diagram with `vars: {d2-config: {layout-engine: elk}}`.
- **Nothing else to install:** no Java, Node or browser.
- **Safe with diagrams from anyone:** see [Security](#security).
- **For other plugins too:** it provides `diagram.v1`, so any plugin can ask it for a drawing, as SVG.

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

You don't need any.

| Key | Default | Description |
|---|---|---|
| `timeout` | `15s` | The longest one diagram can take to draw, from `1s` to `5m`. After that it isn't drawn, and its page shows why |

## Security

Each diagram is drawn by a process of its own, so a bad one can't harm the plugin:

- It is stopped after `timeout`.
- It can't read files of the host: imports (`...@file`) find nothing.
- Its environment has only `GOMEMLIMIT`.
- At most half the CPUs draw at the same time.
- The SVG has no scripts, and the docs plugin shows it as an image.

To draw one by hand, run `diagram-d2 --render`. It reads `{"language", "source", "theme"}` on stdin, and writes the SVG to stdout. When the source has a mistake, it exits with 3 and the reason on stderr.

The docs plugin keeps the drawings, so a diagram is drawn once for each theme until it changes.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="diagram-d2"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `diagram_d2_renders_total` | counter | `result` | Diagrams asked for, by [result](#results) |
| `diagram_d2_render_duration_seconds` | histogram | `result` | How long drawing a diagram takes, in its own process. `busy` isn't timed |
| `diagram_d2_render_slots` | gauge | | Diagrams that can be drawn at once: half the CPUs, at least one |
| `diagram_d2_render_slots_busy` | gauge | | Diagrams being drawn now. When this stays at `diagram_d2_render_slots`, more are asked for than can be drawn |

### Results

| `result` | When |
|---|---|
| `success` | It was drawn. |
| `bad_source` | The diagram has a mistake. |
| `timeout` | It took longer than `timeout`. |
| `too_large` | The SVG was too big. |
| `failed` | The drawing process crashed. |
| `busy` | It waited too long for its turn, and wasn't drawn. |

## Development

```sh
make build
make test
```

Fonts: Inter 4.1 (SIL OFL, `fonts/LICENSE-Inter.txt`). D2 is MPL-2.0.
