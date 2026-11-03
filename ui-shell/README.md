# ui-shell

Provides `ui.v1` for [kigumi](https://github.com/kigumi/kigumi): the shared page chrome (`<kigumi-shell>`), base styles (`kit.css`), an icon sprite and a home page at `/home/`. Core serves these files publicly under `/_kigumi/ui/` so every plugin page can use them. Without this plugin all pages still work, just unstyled.

Go standard library only; the web files are embedded, there is no build step for the front end.

## Install

```yaml
plugins:
  - name: ui-shell
    run: ./kigumi-plugins/ui-shell/bin/ui-shell
    config:
      title: Acme Platform
      accent: "#2457c5"
```

The plugin stays at health `503` until it has a config; core pushes `{}` or your values at start.

With `permissions.pluginAccess: true`, users need `plugin.access` on `ui-shell`; otherwise `/` redirects to a 403 landing page.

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

Plain HTML (headings, tables, form controls, buttons, `code`, `pre`, `dl`) is styled by `kit.css` with no classes. Forms do not stack by default: add `.k-form` to stack full-width fields, or `.k-toolbar` to lay controls out inline. Extra classes: `.k-card`, `.k-grid`, `.k-badge`, `.k-muted`, `.k-form`, `.k-toolbar`, `.k-error`. Colours are CSS variables (`--k-bg`, `--k-fg`, `--k-muted`, `--k-line`, `--k-soft`, `--k-accent`, `--k-accent-fg`, `--k-danger`, `--k-ok`). Light and dark follow the system, or `<html data-theme="light|dark">`.

## JavaScript API

`<kigumi-shell>` draws the top bar (title, theme toggle, user menu or Sign in link), the sidebar from `/_kigumi/nav` (a drawer below 768 px) and puts the page in its content area. With the `bare` attribute it shows only the title and theme toggle and centres the page in a card, without fetching anything; use it for a login page.

On the element:

| Member | Description |
|---|---|
| `user` | Promise of the signed-in user `{sub, name?, email?, groups, guest}`, or `null` (no user, `bare`, or `/_kigumi/me` failed) |
| `nav` | Promise of the nav items `[{label, icon, order, path}]` in core's order, or `[]` on failure or with `bare` |
| `notify(message, level)` | Shows a toast; `level` is `info` (default), `ok` or `error`; hidden after 5 s |
| `theme` | `"system"`, `"light"` or `"dark"`; settable, stored in `localStorage` key `kigumi.theme` and applied as `<html data-theme>` |

`user` and `nav` exist as soon as the element is defined:

```html
<script type="module">
  await customElements.whenDefined("kigumi-shell");
  const shell = document.querySelector("kigumi-shell");
  const user = await shell.user;
  shell.notify(user ? `Hello, ${user.name ?? user.sub}` : "Not signed in", "ok");
</script>
```

When `/_kigumi/nav` answers `401` and core knows a login page, the shell redirects there with `?next=` set to the current page. When `/_kigumi/me` or `/_kigumi/nav` is unavailable, the shell shows a banner and the page itself still works.

## Home page

`GET /` (the mount, `/home/` by default) greets the user and shows a card for every nav item except Home itself. Other paths answer an HTML `404` page in the shell. Links use `X-Forwarded-Prefix` when it is a clean absolute path, else `/home`.

## Icons

Icon names for `ui.nav.icon`: `home`, `list`, `shield`, `users`, `user`, `settings`, `box`, `book`, `code`, `database`, `git-branch`, `rocket`, `chart`, `key`, `lock`, `search`, `server`, `cloud`, `file`, `layers`. An unknown name shows the label's first letter.

## Served files

`GET|HEAD /_kigumi/cap/ui.v1/{kit.css,shell.js,icons.svg}` with a strong `ETag` and `Cache-Control: no-cache`; a matching `If-None-Match` gives `304`.

## Licence

Icons are from [Lucide](https://lucide.dev) (ISC); the licence text is in `web/LICENSE-icons`.
