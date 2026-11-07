# Branding

Colours, logo, favicon, design tokens and a custom stylesheet.

## Colours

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

## Logo and favicon

`logo` replaces the letter mark at the left of the top bar, next to the title, in the full and the `bare` (login) shell. It is drawn `var(--k-logo-height)` high (1.6rem by default, the mark's size) and at most 10rem wide (7rem below 768 px), keeping its aspect ratio; give an SVG a `viewBox`. With `logoDark` the shell swaps the image whenever the theme in effect changes, chosen or from the system. The shell adds `<link rel="icon">` for `favicon` (or the logo) unless the page has one; core serves nothing at `/favicon.ico`.

The files are checked by content, not name: PNG, WebP and (favicon only) ICO by their signature, SVG by parsing it. An SVG must be well-formed XML with an `<svg>` root and must not run code or load anything: no `<script>`, `<foreignObject>` or other embedding elements, no `on*` attributes or `javascript:` values, no links or `url()` except to `#fragments` of itself (and `data:image` in `href`), no `@import`, entity declarations or processing instructions other than `<?xml?>`. Pages show it with `<img>`, where scripts never run; the check covers someone opening its URL directly. SVGs are also sent with a restrictive `Content-Security-Policy` as a second guard, which core passes through on its public file route.

`examples/` has a sample `logo.svg`, `logo-dark.svg` and `brand.css` to try it out (`logo: ./kigumi-plugins/ui-shell/examples/logo.svg`, relative to core's directory).

## Tokens and stylesheet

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

Files are read when a config is applied: a missing, unreadable, oversized or wrongly typed file makes the config invalid, which changes nothing. Editing a file later has no effect until core pushes the config again or the plugin restarts. Relative paths resolve against the plugin's working directory; absolute paths are recommended. Since the plugin reads host files it declares `runtime.localFs` (see [Install](../README.md#configuration)).

Everything branding produces is public: `kit.css` (with the token values and the `css` file) and the logo and favicon are served to anyone, signed in or not, because the login page loads them. Put nothing secret in these files.
