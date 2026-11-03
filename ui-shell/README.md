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

Add the three tags to any page. Keep `blocking="render"` on the script: the browser then waits for the shell before the first paint, so the top bar and sidebar are there when the page (or a view transition into it) is shown:

```html
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>
<kigumi-shell>
  ...the plugin's page...
</kigumi-shell>
```

Plain HTML (headings, tables, form controls, buttons, `code`, `pre`, `dl`) is styled by `kit.css` with no classes. Forms do not stack by default: add `.k-form` to stack full-width fields, or `.k-toolbar` to lay controls out inline. Extra classes: `.k-card`, `.k-grid`, `.k-badge`, `.k-muted`, `.k-form`, `.k-toolbar`, `.k-error`, `.k-title` (heading with actions on the right), `.k-tabs` (links as tabs; mark the current one `aria-current="page"`) and `.k-menu` (a `<details>` dropdown: `<details class="k-menu"><summary aria-label="More">…</summary><div>links or buttons</div></details>`; the shell closes it on an outside click or Escape). A button with `data-k-copy="<id>"` copies that element's text and shows a toast. A `<form data-k-autosubmit>` submits itself (`requestSubmit()`) when one of its `<select>`s changes; keep a submit button in it for pages seen without JavaScript. Text is set in Inter and code in JetBrains Mono, both bundled. Colours are CSS variables (`--k-bg`, `--k-fg`, `--k-muted`, `--k-line`, `--k-soft`, `--k-accent`, `--k-accent-fg`, `--k-danger`, `--k-ok`). Light and dark follow the system, or `<html data-theme="light|dark">`.

## JavaScript API

`<kigumi-shell>` draws the top bar (title, light/dark toggle, user menu or Sign in link), the sidebar from `/_kigumi/nav` (a drawer below 768 px) and puts the page in its content area. With the `bare` attribute it shows only the title and theme toggle and centres the page in a card, without fetching anything; use it for a login page.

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

On screens 768 px and wider, the sidebar button at the left of the top bar collapses the sidebar to a rail of icons, with each label as a tooltip, and expands it again. The choice is kept in `localStorage` key `kigumi.nav` and applied as `<html data-k-nav="rail">` before the page draws. On narrower screens that button is replaced by the menu button, which opens the sidebar as a drawer with full labels.

The theme button switches between light and dark: its icon shows the theme in effect (sun or moon), whether chosen or taken from the system setting, and follows the system live while nothing is chosen. A click stores the opposite theme. While a choice is stored, the user menu offers "Match system theme", which clears it. In `bare` mode the toggle works the same, without the reset item.

When `/_kigumi/nav` answers `401` and core knows a login page, the shell redirects there with `?next=` set to the current page. When `/_kigumi/me` or `/_kigumi/nav` is unavailable, the shell shows a banner and the page itself still works.

## Navigation

Every link is a normal full page load; the shell only makes it look smooth:

- **Chrome from cache.** The last `/_kigumi/me` and `/_kigumi/nav` answers are kept in `sessionStorage` under `kigumi.shell.v1` as `{me, nav}` (the user's name, email, groups, the login/logout paths and the nav items; per tab, gone when the tab closes). On the next page the top bar and sidebar are drawn from it at once, then redrawn only if the fresh answers differ. The cache is cleared on Sign out, on any `bare` page (the login page), when a fresh `me` shows another user or no user, and when `me` or `nav` answers `401`. `user` and `nav` on the element always resolve to the fresh answers. The banner shows only when there is nothing usable: a fresh request failed and the cache has no valid copy.
- **No layout shift.** Until `shell.js` defines the element, `kit.css` reserves the top bar, sidebar and content padding (`kigumi-shell:not(:defined)`, with a `bare` variant), using the `--k-shell-bar`, `--k-shell-side` and `--k-shell-max` tokens the chrome also uses.
- **View transitions.** `kit.css` opts into cross-document view transitions (`@view-transition`), unless the user prefers reduced motion. The content cross-fades for 150 ms; the top bar and the desktop sidebar (exposed as `::part(header)` and `::part(nav)`) keep their place. Browsers without support navigate as before.
- **Hover prefetch.** Outside `bare` mode the shell adds Speculation Rules that prefetch same-origin links on hover (`eagerness: "moderate"`), except `/_kigumi`, `/api` and the auth provider's mount (the first segment of `login`/`logout`), each with everything below it. Skipped where the browser does not support them or when `/_kigumi/me` could not be read. Prefetching issues ordinary `GET` requests for pages the user may never open, so plugin pages must not change state on `GET`.

## Home page

`GET /` (the mount, `/home/` by default) greets the user and shows a card (icon and label) for every nav item except Home itself. Other paths answer an HTML `404` page in the shell. Links use `X-Forwarded-Prefix` when it is a clean absolute path, else `/home`.

## Icons

Icon names for `ui.nav.icon`: `home`, `list`, `shield`, `users`, `user`, `settings`, `box`, `book`, `code`, `database`, `git-branch`, `rocket`, `chart`, `key`, `lock`, `search`, `server`, `cloud`, `file`, `layers`. An unknown name shows the label's first letter.

## Served files

`GET|HEAD /_kigumi/cap/ui.v1/{kit.css,shell.js,icons.svg,inter.woff2,jetbrains-mono.woff2}` with a strong `ETag`; a matching `If-None-Match` gives `304`. The fonts are sent with `Cache-Control: public, max-age=604800`, the rest with `no-cache`. A page whose CSP sets `default-src` needs `font-src 'self'`.

## Licence

Icons are from [Lucide](https://lucide.dev) (ISC); the licence text is in `web/LICENSE-icons`. Besides the nav icons the sprite has `more`, `braces`, `copy` and `download` for pages (`<svg><use href="/_kigumi/ui/icons.svg#i-more"/></svg>`). Inter and JetBrains Mono (latin subsets) are under the SIL Open Font License; see `web/LICENSE-fonts`.
