# ui-shell

Provides `ui.v1` for [kigumi](https://kigumi.sadman.xyz/kigumi): the shared page chrome (`<kigumi-shell>`), base styles (`kit.css`), an icon sprite, a home page at `/home/` and a login chooser at `/home/login`. Core serves these files publicly under `/_kigumi/ui/` so every plugin page can use them. Without this plugin all pages still work, just unstyled.

Go standard library only; the web files are embedded, there is no build step for the front end.

## Install

```yaml
plugins:
  - name: ui-shell
    run: ./kigumi-plugins/ui-shell/bin/ui-shell
    config:
      title: Acme Platform
      colors:
        primary: "#2457c5"
```

The plugin stays at health `503` until it has a config; core pushes `{}` or your values at start.

The manifest declares `runtime.localFs`, since branding files are read from the host, so the plugin runs as a managed child; run externally it needs `sharedFs: true` and the files on its own host.

With `permissions.pluginAccess: true`, users need `plugin.access` on `ui-shell`; otherwise `/` redirects to a 403 landing page.

## Config

| Key | Type | Default | Description |
|---|---|---|---|
| `title` | string, 1 to 64 characters | `kigumi` | Name shown in the top bar |
| `colors` | object `{primary, secondary, header}` of `#rrggbb` or `#rgb` colours, each optional | `primary: "#2457c5"` | Brand colours; the dark theme and the text on each are derived. See [Colours](#colours) |
| `logo` | path to an SVG, PNG or WebP file, at most 512 KiB | none | Shown in the top bar instead of the letter mark, also on the login page |
| `logoDark` | path, same rules | `logo` | The logo in the dark theme; needs `logo` |
| `favicon` | path to an ICO, PNG, SVG or WebP file, at most 512 KiB | `logo` | The pages' icon; without either, pages have none |
| `styles` | object `{base, light, dark}` of token values | none | Overrides of `kit.css` tokens; see [Tokens](#tokens-and-stylesheet) |
| `css` | path to a file, at most 256 KiB | none | A stylesheet appended to `kit.css`; see [Tokens](#tokens-and-stylesheet) |

Unknown keys are rejected. Environment: `KIGUMI_TOKEN` (required), `KIGUMI_PLUGIN_NAME`, `KIGUMI_LISTEN` (`unix:<path>`), `KIGUMI_CONFIG`. Default `-listen` is `127.0.0.1:9103`.

## Branding

### Colours

Most installations need only this:

```yaml
    config:
      colors:
        primary: "#0b6e4f"    # links, buttons, focus rings, the current nav item
        secondary: "#f59e0b"  # secondary buttons, badges and chips, the current tab's underline
        header: "#0b3d2e"     # top bar background
```

Each key is optional and takes `#rrggbb` or `#rgb`; unknown keys are rejected. Each colour sets two tokens, the colour and the text on it (see the [token table](#tokens-and-stylesheet)):

| Key | Tokens | Light theme | Dark theme |
|---|---|---|---|
| `primary` | `primary`, `primary-fg` | the colour | the colour mixed 70 % with white (in oklab) |
| `secondary` | `secondary`, `secondary-fg` | the colour | the colour mixed 70 % with white (in oklab) |
| `header` | `header-bg`, `header-fg` | the colour | the same colour |

The dark theme lightens `primary` and `secondary` so links and fills stay visible on a dark page. The header keeps its colour: a brand bar usually stays the same whatever the theme, and a dark bar already suits a dark page. To have it differ, set `styles.dark.header-bg` (and `header-fg`).

The text on each colour (`*-fg`) is white or near-black (`#0c0c0e`), whichever has the higher WCAG contrast ratio against that theme's colour; it is worked out when the config is applied, for each theme. Inside the top bar the title, icons, theme toggle, user button and nav toggle use `header-fg`, and so does the focus ring, so they stay visible on any bar colour; the user menu that opens from it keeps the page's colours.

Without `secondary` and `header` the page looks as it does by default: secondary buttons on the surface colour, grey badges and chips, the current tab underlined in `primary`, and a translucent top bar in the page colour.

### Logo and favicon

`logo` replaces the letter mark at the left of the top bar, next to the title, in the full and the `bare` (login) shell. It is drawn `var(--k-logo-height)` high (1.6rem by default, the mark's size) and at most 10rem wide (7rem below 768 px), keeping its aspect ratio; give an SVG a `viewBox`. With `logoDark` the shell swaps the image whenever the theme in effect changes, chosen or from the system. The shell adds `<link rel="icon">` for `favicon` (or the logo) unless the page has one; core serves nothing at `/favicon.ico`.

The files are checked by content, not name: PNG, WebP and (favicon only) ICO by their signature, SVG by parsing it. An SVG must be well-formed XML with an `<svg>` root and must not run code or load anything: no `<script>`, `<foreignObject>` or other embedding elements, no `on*` attributes or `javascript:` values, no links or `url()` except to `#fragments` of itself (and `data:image` in `href`), no `@import`, entity declarations or processing instructions other than `<?xml?>`. Pages show it with `<img>`, where scripts never run; the check covers someone opening its URL directly. SVGs are also sent with a restrictive `Content-Security-Policy` as a second guard, which core passes through on its public file route.

`examples/` has a sample `logo.svg`, `logo-dark.svg` and `brand.css` to try it out (`logo: ./kigumi-plugins/ui-shell/examples/logo.svg`, relative to core's directory).

### Tokens and stylesheet

`styles` sets `kit.css` tokens by name, without the `--k-` prefix: `primary` sets `--k-primary`. `base` applies to both themes, `light` and `dark` to one theme and win over `base`. The values are baked into the served `kit.css` after its defaults, for both ways a theme is chosen (the system setting and `<html data-theme>`), so they cost no extra request and the page never flashes the default look.

```yaml
  - name: ui-shell
    run: ./kigumi-plugins/ui-shell/bin/ui-shell
    config:
      title: Acme Platform
      colors:
        primary: "#c2410c"
        header: "#1c1917"
      logo: /etc/kigumi/acme-logo.svg
      logoDark: /etc/kigumi/acme-logo-dark.svg
      favicon: /etc/kigumi/acme.ico      # default: the logo
      styles:
        base:
          radius: 4px
          font: '"Acme Sans", "Inter", sans-serif'
        light:
          bg: "#fffbf5"
        dark:
          bg: "#140f0a"
          primary: "#fb923c"
      css: /etc/kigumi/acme.css     # @font-face for Acme Sans, one-off rules
```

| Token | Light default | Dark default | Used for |
|---|---|---|---|
| `bg` | `#fafafa` | `#0c0c0e` | Page background |
| `fg` | `#18181b` | `#ececf0` | Text |
| `muted` | `#6b6b76` | `#9a9aa6` | Secondary text, table headings |
| `line` | `#e4e4e7` | `#26262b` | Borders and rules |
| `soft` | `#f1f1f3` | `#19191d` | Hover and code backgrounds |
| `surface` | `#ffffff` | `#131316` | Cards, inputs, menus |
| `primary` | `colors.primary` (`#2457c5`) | `colors.primary` mixed 70 % with white | Links, buttons, focus rings, the current nav item |
| `primary-fg` | `#ffffff`, or derived from `colors.primary` | `#0c0c0e`, or derived | Text on the primary colour |
| `secondary` | unset: secondary buttons use `surface`, badges and chips `soft` (border `line`), the current tab `primary` | unset, likewise | Secondary buttons, `.k-badge`, the user menu's group chips, the current `.k-tabs` underline; badges a plugin colours itself (the catalog's kinds) keep their colours |
| `secondary-fg` | unset: `fg` on secondary buttons, `muted` on badges and chips | unset, likewise | Text on the secondary colour |
| `header-bg` | unset: `bg` at 82 % over the page, blurred, with a `line` border | unset, likewise | Top bar background (also its bottom border) |
| `header-fg` | unset: `fg` for the title, `muted` for the icons, `primary` focus rings | unset, likewise | Text, icons and focus rings in the top bar |
| `danger` | `#c62828` | `#ff7b72` | Errors, `button.danger` |
| `danger-fg` | `#ffffff` | `#0c0c0e` | Text on `button.danger` |
| `ok` | `#1a7f4b` | `#4cc38a` | Success toasts, the `ok` tone |
| `warning` | `#b45309` | `#f0b429` | The `warning` tone |
| `info` | `#0b6bcb` | `#6cb6ff` | The `info` tone |
| `shadow` | `0 1px 2px rgb(0 0 0 / 0.04), 0 1px 1px rgb(0 0 0 / 0.03)` | `none` | Cards and secondary buttons |
| `radius` | `8px` | same | Corners of cards, inputs, buttons and menus; code, menu items and the shell's nav links and mark use a little less. Badges and chips stay pills |
| `gap` | `1rem` | same | Space below blocks and between grid cards |
| `font` | `"Inter", -apple-system, "Segoe UI", Roboto, "Noto Sans", "Helvetica Neue", Arial, sans-serif` | same | Text |
| `mono` | `"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, Consolas, monospace` | same | Code |
| `logo-height` | `1.6rem` | same | Height of the `logo` in the top bar |

Precedence, last wins: kit.css's defaults, then the tokens derived from `colors`, then `styles.base` (both themes, used as given), then `styles.light` or `styles.dark`, then the `css` file. So with

```yaml
      colors:
        primary: "#0b6e4f"
      styles:
        dark:
          primary: "#34d399"
```

the light theme uses `#0b6e4f` and the dark theme `#34d399` instead of the computed mix; `primary-fg` is still derived from `colors.primary` in both, so set `styles.dark.primary-fg` too if the text on it needs to change. A `styles.base.primary` would replace both themes' colour. The unset tokens (`secondary`, `header-bg` and their `-fg`) can be set through `styles` as well; set a colour and its `-fg` together, since only `colors` derives the text. An unknown token is a config error that lists the valid names; the `--k-shell-*` geometry cannot be set.

Values are checked so they stay inside one declaration: at most 200 characters, no line breaks or control characters, none of `;` `{` `}` `<` `>` `\` `!` `@`, no `/*`, `*/`, `url(`, `src(`, `image-set(` or `expression(`, and quotes and brackets must close.

`css` is read and appended after the token overrides, so its rules win over everything else in `kit.css`. Use it for `@font-face` (a custom `font` needs one) and small one-off rules. A `url()` in it loads from the page's origin, so it is subject to the pages' CSPs: the login page (auth-basic) allows `'self'` and `data:` for images and `'self'` for fonts. Inline fonts as `data:` URLs or reference files served by a plugin; external URLs are blocked there and would make every page depend on another host.

Files are read when a config is applied: a missing, unreadable, oversized or wrongly typed file makes the config invalid, which changes nothing. Editing a file later has no effect until core pushes the config again or the plugin restarts. Relative paths resolve against the plugin's working directory; absolute paths are recommended. Since the plugin reads host files it declares `runtime.localFs` (see [Install](#install)).

Everything branding produces is public: `kit.css` (with the token values and the `css` file) and the logo and favicon are served to anyone, signed in or not, because the login page loads them. Put nothing secret in these files.

## Using it in a plugin page

Add the three tags to any page. Keep `blocking="render"` on the script: the browser then waits for the shell before the first paint, so the top bar and sidebar are there when the page (or a view transition into it) is shown:

```html
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>
<kigumi-shell>
  ...the plugin's page...
</kigumi-shell>
```

Plain HTML (headings, tables, form controls, buttons, `code`, `pre`, `dl`) is styled by `kit.css` with no classes. Forms do not stack by default: add `.k-form` to stack full-width fields, or `.k-toolbar` to lay controls out inline. Extra classes: `.k-card`, `.k-grid`, `.k-badge`, `button.secondary`, `button.danger` (for what destroys or cannot be undone), `.k-banner` (a notice about the page), `.k-muted`, `.k-form`, `.k-toolbar`, `.k-error`, `.k-title` (heading with actions on the right), `.k-tabs` (links as tabs; mark the current one `aria-current="page"`) and `.k-menu` (a `<details>` dropdown: `<details class="k-menu"><summary aria-label="More">…</summary><div>links or buttons</div></details>`; the shell closes it on an outside click or Escape), `.k-actions` (on a table's last `th` and `td`: a row's actions, such as its `.k-menu`, at the row's end and only as wide as they are). A button with `data-k-copy="<id>"` copies that element's text and shows a toast. A `<form data-k-autosubmit>` submits itself (`requestSubmit()`) when one of its `<select>`s changes; keep a submit button in it for pages seen without JavaScript. Text is set in Inter and code in JetBrains Mono, both bundled. Tones colour a thing by what it means: `.k-tone-info`, `.k-tone-ok`, `.k-tone-warning` or `.k-tone-danger` sets `--k-tone`, which `.k-badge` and `.k-banner` take (`<span class="k-badge k-tone-danger">deprecated</span>`). Colours are CSS variables (`--k-bg`, `--k-fg`, `--k-muted`, `--k-line`, `--k-soft`, `--k-primary`, `--k-primary-fg`, `--k-danger`, `--k-ok`, `--k-warning`, `--k-info`; `--k-secondary`, `--k-secondary-fg`, `--k-header-bg` and `--k-header-fg` only when configured, so use them with a fallback). Light and dark follow the system, or `<html data-theme="light|dark">`.

## JavaScript API

`<kigumi-shell>` draws the top bar (title, light/dark toggle, user menu or Sign in link), the sidebar from `/_kigumi/nav` (a drawer below 768 px) and puts the page in its content area. With the `bare` attribute it shows only the title and theme toggle and centres the page in a card, without fetching the navigation; use it for a login page. There, `class="k-signin"` spaces the content, `data-k-title` on an element fills in the title, and a hidden `<a data-k-logins>` shows, linking to the chooser, when `/_kigumi/me` lists more than one way to sign in. With `tone="info|ok|warning|danger"` the top bar takes that tone's colour, strong and the same in both themes, with white text, so a page tells at a glance where one is (an entity in production, say).

On the element:

| Member | Description |
|---|---|
| `user` | Promise of the signed-in user `{sub, name?, email?, groups, guest}`, or `null` (no user, `bare`, or `/_kigumi/me` failed) |
| `nav` | Promise of the nav items `[{label, icon, order, path}]` in core's order, or `[]` on failure or with `bare` |
| `notify(message, level)` | Shows a toast; `level` is `info` (default), `ok`, `warning` or `error` (or `danger`); hidden after 5 s |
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

The top bar reads `/_kigumi/me`: `user`, `login` (where to sign in: the chooser below when there are several ways, else the one login page) and `logout` (the sign-out path of the provider that signed this user in). Signed-in users get a user menu with Your profile, a link to `profile` when it is set, and Sign out, a `POST` to `logout`; guests see "Guest" and a Sign in link to `login` with `?next=` set to the current page, and no Sign out. When `/_kigumi/nav` answers `401` and `login` is set, the shell redirects there with `?next=` set to the current page. When `/_kigumi/me` or `/_kigumi/nav` is unavailable, the shell shows a banner and the page itself still works.

## Navigation

Every link is a normal full page load; the shell only makes it look smooth:

- **Chrome from cache.** The last `/_kigumi/me` and `/_kigumi/nav` answers are kept in `sessionStorage` under `kigumi.shell.v1` as `{me, nav}` (the user's name, email, groups, the login paths (`logins`, `login`), the logout path and the nav items; per tab, gone when the tab closes). On the next page the top bar and sidebar are drawn from it at once, then redrawn only if the fresh answers differ. The cache is cleared on Sign out, on any `bare` page (the login page), when a fresh `me` shows another user or no user, and when `me` or `nav` answers `401`. `user` and `nav` on the element always resolve to the fresh answers. The banner shows only when there is nothing usable: a fresh request failed and the cache has no valid copy.
- **No layout shift.** Until `shell.js` defines the element, `kit.css` reserves the top bar, sidebar and content padding (`kigumi-shell:not(:defined)`, with a `bare` variant), using the `--k-shell-bar`, `--k-shell-side` and `--k-shell-max` tokens the chrome also uses.
- **View transitions.** `kit.css` opts into cross-document view transitions (`@view-transition`), unless the user prefers reduced motion. The content cross-fades for 150 ms; the top bar and the desktop sidebar (exposed as `::part(header)` and `::part(nav)`) keep their place. Browsers without support navigate as before.
- **Hover prefetch.** Outside `bare` mode the shell adds Speculation Rules that prefetch same-origin links on hover (`eagerness: "moderate"`), except `/_kigumi`, `/api` and every auth provider's mount (the first segment of each `logins[].href` and of `logout`), each with everything below it, and the `login` page itself. Only the exact `login` path is skipped, since it may be the chooser under the shell's own mount (`/home/login`), and `/home` must stay prefetchable. Skipped where the browser does not support them or when `/_kigumi/me` could not be read. Prefetching issues ordinary `GET` requests for pages the user may never open, so plugin pages must not change state on `GET`.

## Home page

`GET /` (the mount, `/home/` by default) greets the user and shows a card (icon and label) for every nav item except Home itself. Other paths, except `login` (the [login chooser](#login-chooser)), answer an HTML `404` page in the shell. Links use `X-Forwarded-Prefix` when it is a clean absolute path, else `/home`.

## Login chooser

`GET <mount>/login` (`/home/login` by default) is the sign-in page when kigumi has more than one way in (SSO, password, guest, ...). Core sends unauthenticated users to it, as `login?next=<path>`, when `ui.v1` is installed and at least two auth providers have a login page; with one, core sends them straight to that provider's page. Core lets everyone reach it without signing in.

It is a `bare` shell page, so the title, logo and colours of the branding apply. Its script reads `/_kigumi/me` and:

- takes `next` from the query when it is a same-site path (a leading `/` not followed by `/`, `\` or a space or control character, and no control characters anywhere), else `/`;
- sends a signed-in user (not a guest) straight to `next`; a guest sees the choices, so they can sign in for real;
- lists one link per entry of `logins` (`{name, label, href}`), labelled with `label`, to `href?next=<next>`; entries whose `href` is not a same-site path are dropped. The first link has focus;
- with exactly one entry, goes straight to it; with none, says that no sign-in methods are configured; if `/_kigumi/me` fails, says so with a Try again link.

The response has `Cache-Control: no-store`, `X-Frame-Options: DENY` and a CSP like auth-basic's login page (`default-src 'none'`, `connect-src 'self'` for `/_kigumi/me`, `frame-ancestors 'none'`). Its one inline script is static, kept in `web/login.js`, and allowed by its SHA-256 hash in `script-src`, so nothing else inline can run. Without JavaScript the page says it needs it. Other methods on the path get the plugin's JSON `404`.

## Icons

Icon names for `ui.nav.icon` and an auth plugin's `icon`: `home`, `list`, `shield`, `users`, `user`, `settings`, `box`, `book`, `code`, `database`, `git-branch`, `rocket`, `chart`, `key`, `lock`, `search`, `server`, `cloud`, `file`, `layers`. On a nav item an unknown name shows the label's first letter; an auth plugin rejects it.

Besides these the sprite has `more`, `braces`, `copy` and `download` for pages (`<svg><use href="/_kigumi/ui/icons.svg#i-more"/></svg>`).

## Served files

`GET|HEAD /_kigumi/cap/ui.v1/{kit.css,shell.js,icons.svg,inter.woff2,jetbrains-mono.woff2}`, plus `logo`, `logo-dark` and `favicon` when configured (with the type found in the file), each with a strong `ETag`; a matching `If-None-Match` gives `304`. The fonts are sent with `Cache-Control: public, max-age=604800`, the rest with `no-cache`. A page whose CSP sets `default-src` needs `font-src 'self'`.

## Licence

Icons are from [Lucide](https://lucide.dev) (ISC); the licence text is in `web/LICENSE-icons`. Inter and JetBrains Mono (latin subsets) are under the SIL Open Font License; see `web/LICENSE-fonts`.
