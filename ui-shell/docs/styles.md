# Styles

`kit.css` styles plain HTML: headings, tables, forms, buttons, `code`, `pre`, `dl` and images need no classes. This page lists the classes for the rest.

Add the shell first: see [Start a page](plugin-pages.md#start-a-page).

## Layout

| Class | Use it for |
|---|---|
| `.k-crumbs` | Breadcrumbs, above the title: links with `›` between them, and the page itself last. |
| `.k-title` | A heading with its actions on the right. |
| `.k-subhead` | An `h2` or `h3` over a group, such as a grid of cards. |
| `.k-card` | A box. |
| `.k-card-foot` | A card's last line, such as its owner. It lines up across cards in a row. |
| `.k-grid` | Cards side by side. |
| `.k-grid.k-grid-wide` | Fewer and wider ones, two beside each other on most screens. |
| `.k-split` | A side column beside the main one: `<div class="k-split"><nav>…</nav><div>…</div></div>`. It stays in view. A third child is a column on the right, hidden below 1100 px. |
| `.k-toolbar` | Controls in a row. |
| `.k-list` | A `ul` of short things under each other, with lines between them and no bullets. |
| `.k-result` | A result to see at a glance: a `.k-mark`, then what it is for. |
| `.k-mark` | A grade or level, large, in a tone or a named colour. Use one for the result people come for, and a `.k-badge` for the rest. |
| `.k-progress` | On a `<progress>`: how far something is, in a tone or a named colour. |

## Text and badges

| Class | Use it for |
|---|---|
| `.k-muted` | Less important text. |
| `.k-meta` | Small details, such as when or by whom. |
| `.k-badge` | A short label. |
| `.k-badges` | A row of badges. They keep their distance when they wrap, on a phone, and one without a tone has the color of text. |
| `.k-figures` | A few numbers beside each other, each with its name above. They wrap on a phone. |
| `.k-banner` | A notice about the page. |
| `.k-error` | An error. |
| `.k-pulse` | A slow glow, for something that waits for a person. It stays still for people who prefer less motion. |
| `.k-sr` | Text for screen readers only. |

Colour a badge or a banner by what it means, with `.k-tone-info`, `.k-tone-ok`, `.k-tone-warning` or `.k-tone-danger`:

```html
<span class="k-badge k-tone-danger">deprecated</span>
```

The tone sets `--k-tone`, which your own styles can use too.

Figures are a `dl` with a `div` for each:

```html
<dl class="k-figures">
  <div><dt>Coverage</dt><dd>78.4%</dd></div>
  <div><dt>Duplication</dt><dd>2.1%</dd></div>
</dl>
```

For a level or a category, where a tone would say good or bad, use a named colour: `.k-color-gray`, `.k-color-red`, `.k-color-orange`, `.k-color-yellow`, `.k-color-lime`, `.k-color-green`, `.k-color-teal`, `.k-color-blue`, `.k-color-purple`, `.k-color-pink`, `.k-color-bronze`, `.k-color-silver` or `.k-color-gold`. Each has a readable shade for light and for dark. Always show the name too, never the colour alone:

```html
<span class="k-badge k-color-gold">Gold</span>
```

## Bars and hints

`.k-bar` shows what makes up a whole, such as how many services are at each level. Give each part its share and a colour. `.k-bar-large` is a taller one, for the top of a page:

```html
<div class="k-bar" role="img" aria-label="Bronze: 3, Gold: 1">
  <span class="k-tip k-color-bronze" data-tip="Bronze: 3 of 4" style="flex: 3 0 0"></span>
  <span class="k-tip k-color-gold" data-tip="Gold: 1 of 4" style="flex: 1 0 0"></span>
</div>
```

`.k-counts` is a list of links with a count each, to pick one of them. Mark the picked one with `aria-current="true"`:

```html
<ul class="k-counts">
  <li><a class="k-color-bronze" href="?level=bronze"><strong>3</strong>Bronze</a></li>
  <li><a class="k-color-gold" href="?level=gold"><strong>1</strong>Gold</a></li>
</ul>
```

[`bar.js`](plugin-pages.md#barjs) draws the bar for you, and makes its parts clickable. For numbers that change over time, use [`chart.js`](plugin-pages.md#chartjs).

While you load something again, set `aria-busy="true"` on it. It stays, faded, until you remove the attribute.

`.k-tip` shows its `data-tip` in a small bubble when people point at it, or reach it with the keyboard. Keep it to a few words. Phones have no pointer, and screen readers can miss it, so say anything people need somewhere else too, such as in `aria-label`.

## Forms and buttons

| Class | Use it for |
|---|---|
| `.k-form` | Fields under each other, full width. Without it, fields don't stack. |
| `.k-toolbar.k-fields` | Filters with their labels above them. The buttons line up with the fields. |
| `label.k-beside` | One control beside its label, when the two read as a phrase, such as "On" and a date. |
| `.k-toolbar` in a `.k-form` | Buttons that keep their own width, such as Back and Next. |
| `input type="file"` | A file. It needs no class: its button looks like a secondary one. |
| `button.secondary` | A less important action. |
| `button.danger` | An action that destroys something or can't be undone. |
| `.k-small` | Small controls. Put it on one, or on what holds them, such as filters. |

- **`<form data-k-autosubmit>`** submits itself when a `<select>` in it changes. Keep a submit button for people without JavaScript.
- **`data-k-copy="<id>"`** on a button copies that element's text, and shows that it did.
- **`data-k-copy-text="<text>"`** copies the text you give. Use it in sandboxed extensions, where ids aren't kept.

## Tables

| Class | Use it for |
|---|---|
| `.k-actions` | The last `th` and `td`: a row's actions, only as wide as they need. |
| `.k-num` | A number, such as the `th` and `td` of a column of them. Digits line up at the row's end. |
| `.k-middle` | On a `table` of one-line rows: centres the cells vertically. |
| `.k-wide-only` | A less important column, on its `th` and `td`. Phones leave it out. |
| `.k-lines` | A list of a few short lines without bullets, such as in one cell. |
| `.k-scroll` | A box around a wide table, so that it scrolls and the page doesn't. |
| `.k-roomy` | On the cell with the most text: it keeps room for it on a phone. |
| `.k-nowrap` | Text that stays on one line, such as a date. |
| `.k-clip` | On the `th` and `td` of text that can be any length. It is cut to one line. Put the whole text in `title`, and show it in full somewhere. |

For long lists, use [`pager.js`](plugin-pages.md#pagerjs). It draws `.k-pager` with its parts: `.k-pager-range`, `.k-pager-pages`, `.k-pager-gap` and, for pages that are links, `.k-pager-link`. The current page has `aria-current="page"`. Arrows that lead nowhere are disabled, not hidden.

## Tabs, side links and menus

Mark the current link with `aria-current="page"` in both of these:

| Class | Use it for |
|---|---|
| `.k-tabs` | Links as tabs. Those that don't fit go in a More menu, never the current one. |
| `.k-nav` | Links down the side, in nested lists. For a section without a page, use `<details>` with its title as the `<summary>`. |

`.k-menu` is a menu that opens. It closes with a click elsewhere or `Escape`, and opens upwards when there is no room below:

```html
<details class="k-menu"><summary aria-label="More">…</summary><div>links or buttons</div></details>
```

## Dialogs

Use a `<dialog class="k-dialog">`, and open it with `showModal()`. To ask only a yes or no, use [`shell.confirm`](plugin-pages.md#ask-before-you-act).

```html
<dialog class="k-dialog">
  <form class="k-form">
    <header><h2>…</h2></header>
    <p>…</p>
    <label>…</label>
    <footer>…</footer>
  </form>
</dialog>
```

- **A form** holds all parts of the dialog, as above. Don't close such a dialog when people click beside it.
- **`<label class="k-check">`** inside a dialog asks one option. In a form, several of them in a `<fieldset>` with a `<legend>` ask what applies.
- **`.k-dialog-wide`** is for something to read, such as a record. Put its content in `<div class="k-dialog-body" tabindex="-1" autofocus>`, where long code scrolls. It takes the focus, so that no button in it looks chosen. Do close this one on a click beside it (`e.target === dialog`).

## Code colours

[`highlight.js`](plugin-pages.md#show-code) colours JSON and YAML for you. To colour other code, wrap each token in a span with one of these: `.k-hl-keyword`, `.k-hl-string`, `.k-hl-number`, `.k-hl-comment`, `.k-hl-function`, `.k-hl-type`, `.k-hl-constant`, `.k-hl-tag`, `.k-hl-attribute`, `.k-hl-variable`, `.k-hl-inserted`, `.k-hl-deleted` and `.k-hl-heading`.

Their colours are the variables `--k-hl-*`, for both themes.

## Your own styles

Use kigumi's variables, so that your page follows the theme and the [branding](branding.md):

- **Page:** `--k-bg`, `--k-fg`, `--k-muted`, `--k-line`, `--k-soft`
- **Main colour:** `--k-primary`, `--k-primary-fg`
- **Meaning:** `--k-danger`, `--k-ok`, `--k-warning`, `--k-info`
- **Warning as a filled shape:** `--k-warning-fill`, such as for a dot. `--k-warning` is dark in the light theme, for text.

`--k-secondary`, `--k-secondary-fg`, `--k-header-bg` and `--k-header-fg` are there only when the operator set them, so give a fallback. The [token table](branding.md#tokens-and-stylesheet) has them all.

The theme follows the system, or `<html data-theme="light">` or `"dark"` when the person chose. Text is in Inter, and code in JetBrains Mono.
