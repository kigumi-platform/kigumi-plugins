# Branding

Give kigumi your colours, logo and font.

## Colours

Most installations need only this:

```yaml
    config:
      colors:
        primary: "#0b6e4f"    # links, buttons, focus rings, the current nav item
        secondary: "#f59e0b"  # secondary buttons, badges and chips, the current tab's underline
        header: "#0b3d2e"     # top bar background
```

All three are optional. Write a colour as `#rrggbb` or `#rgb`.

From each, kigumi works out the rest:

- **The dark theme.** `primary` and `secondary` become lighter there: 70 % your colour and 30 % white, mixed in oklab. The top bar keeps your colour. To change it, set `styles.dark.header-bg` and `header-fg`.
- **The text on it.** White or near-black (`#0c0c0e`), whichever has the higher WCAG contrast ratio, for each theme. In the top bar, that is also the colour of the icons, buttons and focus rings. The user menu that opens from it keeps the page's colours.

### When a colour isn't set

| Without | You get |
|---|---|
| `secondary` | Secondary buttons in the colour of cards, grey badges and chips, and the current tab underlined in `primary`. |
| `header` | A see-through top bar in the page's colour, with a line under it. |

Badges that a plugin colours itself, such as the catalog's kinds, always keep their colours.

## Logo and favicon

```yaml
    config:
      logo: /etc/kigumi/acme-logo.svg             # default: kigumi's
      logoDark: /etc/kigumi/acme-logo-dark.svg   # default: the logo
      favicon: /etc/kigumi/acme.ico              # default: the logo
```

The logo shows at the left of the top bar, also on the sign-in page. It is 1.6rem high, which `logo-height` changes, and at most 10rem wide, or 7rem on small screens. Give an SVG a `viewBox`.

Use SVG, PNG or WebP. The favicon can also be ICO. kigumi checks what is in the file, not its name.

**An SVG can't run code or load anything.** These are refused:

- `<script>`, `<foreignObject>` and other elements that embed something
- `on*` attributes and `javascript:` values
- links and `url()`, except to its own `#fragments`, and `data:image` in `href`
- `@import`, entity declarations, and processing instructions other than `<?xml?>`

It must also be well-formed XML with an `<svg>` root. As a second guard, SVGs are sent with a strict `Content-Security-Policy`.

- A page with its own `<link rel="icon">` keeps it. Nothing is served at `/favicon.ico`.
- To try it out, use the samples in [`examples/`](../examples): `logo: ./kigumi-plugins/ui-shell/examples/logo.svg`.

## Tokens and stylesheet

To change more than the three colours, set the design tokens in `styles`:

```yaml
  - name: ui-shell
    run: ./kigumi-plugins/ui-shell/bin/ui-shell
    config:
      title: Acme Platform
      colors:
        primary: "#c2410c"
        header: "#1c1917"
      styles:
        base:                       # both themes
          radius: 4px
          font: '"Acme Sans", "Inter", sans-serif'
        light:
          bg: "#fffbf5"
        dark:
          bg: "#140f0a"
          primary: "#fb923c"
      css: /etc/kigumi/acme.css     # @font-face for Acme Sans, one-off rules
```

In CSS, a token's name starts with `--k-`: `primary` is `--k-primary`. The values are part of `kit.css`, so the page never flashes the default look.

| Token | Light default | Dark default | Used for |
|---|---|---|---|
| `bg` | `#fafafa` | `#0c0c0e` | Page background |
| `fg` | `#18181b` | `#ececf0` | Text |
| `muted` | `#6b6b76` | `#9a9aa6` | Secondary text, table headings |
| `line` | `#e4e4e7` | `#26262b` | Borders and rules |
| `soft` | `#f1f1f3` | `#19191d` | Hover and code backgrounds |
| `surface` | `#ffffff` | `#131316` | Cards, inputs, menus |
| `primary` | `colors.primary` (`#2457c5`) | `colors.primary`, lightened | Links, buttons, focus rings, the current nav item |
| `primary-fg` | `#ffffff`, or derived from `colors.primary` | `#0c0c0e`, or derived | Text on the primary colour |
| `secondary` | [not set](#when-a-colour-isnt-set) | not set | Secondary buttons, badges and chips, the current tab's underline |
| `secondary-fg` | [not set](#when-a-colour-isnt-set) | not set | Text on the secondary colour |
| `header-bg` | [not set](#when-a-colour-isnt-set) | not set | Top bar background and its bottom border |
| `header-fg` | [not set](#when-a-colour-isnt-set) | not set | Text, icons and focus rings in the top bar |
| `danger` | `#c62828` | `#ff7b72` | Errors, `button.danger` |
| `danger-fg` | `#ffffff` | `#0c0c0e` | Text on `button.danger` |
| `ok` | `#1a7f4b` | `#4cc38a` | Success toasts, the `ok` tone |
| `warning` | `#b45309` | `#f0b429` | The `warning` tone |
| `info` | `#0b6bcb` | `#6cb6ff` | The `info` tone |
| `shadow` | `0 1px 2px rgb(0 0 0 / 0.04), 0 1px 1px rgb(0 0 0 / 0.03)` | `none` | Cards and secondary buttons |
| `radius` | `8px` | same | Corners of cards, inputs, buttons and menus. Code, menu items and nav links use a little less. Badges stay round |
| `gap` | `1rem` | same | Space below blocks and between grid cards |
| `font` | `"Inter", -apple-system, "Segoe UI", Roboto, "Noto Sans", "Helvetica Neue", Arial, sans-serif` | same | Text |
| `mono` | `"JetBrains Mono", ui-monospace, SFMono-Regular, Menlo, Consolas, monospace` | same | Code |
| `logo-height` | `1.6rem` | same | Height of the `logo` in the top bar |

"Lightened" is the 70 % mix described in [Colours](#colours). An unknown token is an error that lists the ones there are. The sizes of the shell itself, `--k-shell-*`, can't be set.

### Which value wins

The last of these that sets a token wins:

1. The defaults
2. `colors`
3. `styles.base`
4. `styles.light` or `styles.dark`
5. The `css` file

For example, here the light theme uses `#0b6e4f`, and the dark theme uses `#34d399` as you wrote it:

```yaml
      colors:
        primary: "#0b6e4f"
      styles:
        dark:
          primary: "#34d399"
```

**Set a colour in `styles` together with its `-fg`.** Only `colors` works out the text. Above, the text on the dark theme's colour is still the one for `#0b6e4f`. It may need its own `styles.dark.primary-fg`.

### What a value can be

At most 200 characters, on one line, with quotes and brackets closed. These are refused, so a value can't break out of its place:

- the characters `;` `{` `}` `<` `>` `\` `!` `@`
- `/*`, `*/`, `url(`, `src(`, `image-set(` and `expression(`

## Your own CSS

`css` is a file that is added after everything else, so its rules win. Use it for `@font-face`, which a font of your own needs, and for small rules.

**Keep fonts and images on your own site.** The sign-in page of auth-basic allows images from the same site and `data:`, and fonts only from the same site. Files on other hosts are blocked there, and would make every page depend on that host.

## Files

- **Everything here is public.** The sign-in page loads it, so anyone can. Put nothing secret in these files.
- **Changed a file?** Restart the plugin, or let core push the config again. Until then the old one is used.
- **A file that is missing, too big or of the wrong type** makes the config invalid. Nothing changes then.
- **Use absolute paths.** Relative ones start at the plugin's working directory.
- The plugin reads files of the host, so its manifest has `runtime.localFs`.
