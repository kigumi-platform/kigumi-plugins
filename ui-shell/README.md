# ui-shell

Provides `ui.v1` for [kigumi](https://github.com/kigumi/kigumi): the shared page chrome (`<kigumi-shell>`), base styles (`kit.css`), an icon sprite and a home page at `/home/`. Core serves these files publicly under `/_kigumi/ui/` so every plugin page can use them. Without this plugin all pages still work, just unstyled.

Go standard library only; the web files are embedded, there is no build step for the front end.

## Install

```yaml
plugins:
  - name: ui-shell
    command: ./ui-shell/bin/ui-shell
    config:
      title: Acme Platform
      accent: "#2457c5"
```

The plugin stays at health `503` until it has a config; core pushes `{}` or your values at start.

## Config

| Key | Type | Default | Description |
|---|---|---|---|
| `title` | string, 1 to 64 characters | `kigumi` | Name shown in the top bar |
| `accent` | `#rrggbb` hex colour | `#2457c5` | Accent colour; the dark theme lightens it automatically |

Unknown keys are rejected. Environment: `KIGUMI_TOKEN` (required), `KIGUMI_PLUGIN_NAME`, `KIGUMI_LISTEN` (`unix:<path>`), `KIGUMI_CONFIG`. Default `-listen` is `127.0.0.1:9103`.

## Using it in a plugin page

Add the three tags to any page:

```html
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" src="/_kigumi/ui/shell.js"></script>
<kigumi-shell>
  ...the plugin's page...
</kigumi-shell>
```

Plain HTML (headings, tables, forms, buttons, `code`, `pre`, `dl`) is styled by `kit.css` with no classes. Extra classes: `.k-card`, `.k-grid`, `.k-badge`, `.k-muted`, `.k-toolbar`, `.k-error`. Colours are CSS variables (`--k-bg`, `--k-fg`, `--k-muted`, `--k-line`, `--k-soft`, `--k-accent`, `--k-accent-fg`, `--k-danger`, `--k-ok`). Light and dark follow the system, or `<html data-theme="light|dark">`.

## JavaScript API

`<kigumi-shell>` offers `user`, `nav`, `notify(message, level)` and `theme`. The element and this section are filled in with the shell itself (next step).

## Icons

Icon names for `ui.nav.icon`: `home`, `list`, `shield`, `users`, `user`, `settings`, `box`, `book`, `code`, `database`, `git-branch`, `rocket`, `chart`, `key`, `lock`, `search`, `server`, `cloud`, `file`, `layers`. An unknown name shows the label's first letter.

## Served files

`GET|HEAD /_kigumi/cap/ui.v1/{kit.css,shell.js,icons.svg}` with a strong `ETag` and `Cache-Control: no-cache`; a matching `If-None-Match` gives `304`.

## Licence

Icons are from [Lucide](https://lucide.dev) (ISC); the licence text is in `web/LICENSE-icons`.
