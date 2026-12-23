# Building plugin pages

How a plugin page uses the shell: the markup and styles of `kit.css`, the `<kigumi-shell>` element's API, how navigation stays fast, the icons and the files the shell serves.

## Using it in a plugin page

Add the three tags to any page. Keep `blocking="render"` on the script: the browser then waits for the shell before the first paint, so the top bar and sidebar are there when the page (or a view transition into it) is shown:

```html
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>
<kigumi-shell>
  ...the plugin's page...
</kigumi-shell>
```

Plain HTML (headings, tables, form controls, buttons, `code`, `pre`, `dl`, images no wider than their box) is styled by `kit.css` with no classes. Forms do not stack by default: add `.k-form` to stack full-width fields, or `.k-toolbar` to lay controls out inline. Extra classes: `.k-card`, `.k-grid`, `.k-badge`, `button.secondary`, `button.danger` (for what destroys or cannot be undone), `.k-banner` (a notice about the page), `.k-muted`, `.k-meta` (secondary details, such as when or by whom: small and muted), `.k-subhead` (an `h2` or `h3` heading a group, such as a grid of cards, sized for it), `.k-pulse` (a slow glow in the element's tone, for something waiting for a person, such as a badge of a run waiting for approval; still for who prefers less motion), `.k-small` (compact controls: on a `button`, `input` or `select`, or on an element whose controls should all be compact, such as filters; a row's actions in `td.k-actions` are compact already), `.k-middle` (on a `table` of one-line rows: cells centred vertically, not at the top), `.k-card-foot` (a card's last line, such as its owner, kept at the bottom so cards in a row line it up), `.k-sr` (text for assistive technology only, such as a live region), `.k-dialog` (a modal `<dialog>` with `<header>`, content and `<footer>`, opened with `showModal()`; a `<label class="k-check">` inside asks one option; `.k-dialog-wide` makes it wide, for something to read such as a record's details, with its content in a padded `<div class="k-dialog-body">` where long code scrolls; such a dialog should also close on a click beside it, `e.target === dialog`, as one with a form should not; a dialog that asks for input puts its parts in one `<form class="k-form">`, padded as a whole: `<dialog class="k-dialog"><form class="k-form"><header><h2>…</h2></header><p>…</p><label>…</label><footer>…</footer></form></dialog>`), `.k-form` (buttons and selects in a `.k-toolbar` inside it keep their own width), `.k-toolbar`, `.k-error`, `.k-title` (heading with actions on the right), `.k-tabs` (links as tabs; mark the current one `aria-current="page"`; with the shell, tabs past the row's width go into a More menu at its end, the current one never, and without it the row scrolls sideways), `.k-split` (a side column, such as a list of pages, beside the main one, kept in view as the page scrolls: `<div class="k-split"><nav>…</nav><div>…</div></div>`; a third child is a column on the right, such as what is on the page, left out below 1100 px), `.k-nav` (links down the side in nested lists; mark the current one `aria-current="page"`; a section without a page is a `<details>` with its title as the `<summary>`) and `.k-menu` (a `<details>` dropdown: `<details class="k-menu"><summary aria-label="More">…</summary><div>links or buttons</div></details>`; the shell closes it on an outside click or Escape), `.k-actions` (on a table's last `th` and `td`: a row's actions, such as its `.k-menu`, at the row's end and only as wide as they are), `.k-pager` (a pager under a list too long for one page: draw it with [`pager.js`](#pagerjs), with its `.k-pager-range`). A button with `data-k-copy="<id>"` copies that element's text, shows a toast and, for two seconds, a tick and "Copied" in place of its own content; one with `data-k-copy-text="<text>"` copies that text, for an entity page's sandboxed extension, whose copy on the page keeps no ids and whose frame may not use the clipboard. A `<form data-k-autosubmit>` submits itself (`requestSubmit()`) when one of its `<select>`s changes; keep a submit button in it for pages seen without JavaScript. Code is highlighted with a span per token in one of the editor-like groups `.k-hl-keyword`, `-string`, `-number`, `-comment`, `-function`, `-type`, `-constant`, `-tag`, `-attribute`, `-variable`, `-inserted`, `-deleted` and `-heading`, coloured by the matching `--k-hl-*` variables in both themes. Text is set in Inter and code in JetBrains Mono, both bundled. Tones colour a thing by what it means: `.k-tone-info`, `.k-tone-ok`, `.k-tone-warning` or `.k-tone-danger` sets `--k-tone`, which `.k-badge` and `.k-banner` take (`<span class="k-badge k-tone-danger">deprecated</span>`). Colours are CSS variables (`--k-bg`, `--k-fg`, `--k-muted`, `--k-line`, `--k-soft`, `--k-primary`, `--k-primary-fg`, `--k-danger`, `--k-ok`, `--k-warning`, `--k-info`; `--k-secondary`, `--k-secondary-fg`, `--k-header-bg` and `--k-header-fg` only when configured, so use them with a fallback). Light and dark follow the system, or `<html data-theme="light|dark">`.

## JavaScript API

`<kigumi-shell>` draws the top bar (title, light/dark toggle, user menu or Sign in link), the sidebar from `/_kigumi/nav` (a drawer below 768 px) and puts the page in its content area. With the `bare` attribute it shows only the title and theme toggle and centres the page in a card, without fetching the navigation; use it for a login page. There, `class="k-signin"` spaces the content, `data-k-title` on an element fills in the title, and a hidden `<a data-k-logins>` shows, linking to the chooser, when `/_kigumi/me` lists more than one way to sign in. With `admin` it is an administrator's page, never drawn as part of the person's Settings (below). With `tone="info|ok|warning|danger"` the top bar takes that tone's colour, strong and the same in both themes, with white text, so a page tells at a glance where one is (an entity in production, say).

On the element:

| Member | Description |
|---|---|
| `user` | Promise of the signed-in user `{sub, name?, email?, groups, guest}`, or `null` (no user, `bare`, or `/_kigumi/me` failed) |
| `nav` | Promise of the nav items `[{label, icon, order, path}]` in core's order, or `[]` on failure or with `bare` |
| `notify(message, level)` | Shows a toast; `level` is `info` (default), `ok`, `warning` or `error` (or `danger`); hidden after 5 s |
| `confirm({title, message, confirm, tone, checkbox})` | Asks in a modal dialog; resolves `true` when the user agrees, `false` for Cancel or Escape. `confirm` labels the agreeing button (default `OK`); `tone: "danger"` styles it as destructive and focuses Cancel; `checkbox: {label, checked}` asks one option with the question, and the answer is then `{confirmed, checked}` (as the catalog's extension `confirm`; an older shell answers a boolean, the box left unticked). Feature-detect it (`shell.confirm ? … : confirm(…)`) on older shells |
| `theme` | `"system"`, `"light"` or `"dark"`; settable, stored in `localStorage` key `kigumi.theme` and applied as `<html data-theme>`. For a signed-in person whose preferences core keeps, it is saved with core too, so their other browsers follow; a toast says when that fails, and the choice still applies here |
| `savePreferences(change)` | Saves the signed-in person's preferences with core (`PUT /_kigumi/me/preferences`): the fields in `change` (`timezone`, `theme`; `""` clears one) on top of what core has now, so a page never clears a field it does not know. Resolves to the preferences saved, applies the theme, and reloads the page when the time zone changed; rejects with the reason, such as when core keeps no sessions. Feature-detect it: an older shell has none |
| `desktopNotifications` | Desktop notifications in this browser: `state` (`"on"`, `"off"`, `"denied"` when the browser blocks them for the site, or `"unsupported"`), `enable()` (call it from a click: asks the browser's permission and resolves to the new `state`) and `disable()` (answers `state`); stored in `localStorage` key `kigumi.desktop-notifications`. Feature-detect it: an older shell has none |
| `events` | Live events from core's event hub: the browser-visible events addressed to the user or a group of theirs, without data (see the plugin guide's Events). `on(type, fn)` calls `fn(event)` for each CloudEvent of `type` (or `"*"` for all) and answers a function that stops it; when events may have been missed (a new stream, or after core restarted) every listener gets `{type: "relist", relist: true}`, so reload what the page shows; `on("status", fn)` hears `{live}` changes. `live` is whether events arrive now. One tab per browser holds the stream (a Web Lock) and passes events to the others; when it closes another takes over. A dropped stream reconnects at once and resumes; one core refused (signed out, too many open) is tried again after 30 s, doubling to 5 minutes, and every listener then gets a relist. An event only says something changed: ask for it as the page would anyway, and keep a slow poll as a safety net (the bell asks every 5 minutes while live, every minute while not). Feature-detect it: an older shell has none |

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

The theme button switches between light and dark: its icon shows the theme in effect (sun or moon), whether chosen or taken from the system setting, and follows the system live while nothing is chosen. A click stores the opposite theme. While a choice is stored, the user menu offers "Match system theme", which clears it. The choice follows the person: when core keeps their preferences, the shell saves it there and takes it from there on every page load, so it is the same in all their browsers. The first time a browser meets a person with no theme saved, its own earlier choice is saved for them; `localStorage` key `kigumi.theme-saved` remembers whose theme the browser has. In `bare` mode the toggle works the same, without the reset item, and saves nothing. While the theme changes, chosen or the device's, the shell sets `<html data-k-theme-change>` for two frames and `kit.css` turns transitions off under it, so the page changes all at once; a page's own colour transitions need nothing more.

The top bar reads `/_kigumi/me`: `user`, `login` (where to sign in: the chooser below when there are several ways, else the one login page) and `logout` (the sign-out path of the provider that signed this user in). Signed-in users get a user menu with Your profile, a link to `profile` when it is set, Settings, a link to `settings` (the shell's `<mount>/settings` page), the administration and help links plugins add, and Sign out, a `POST` to `logout`; guests see "Guest" and a Sign in link to `login` with `?next=` set to the current page, and no Sign out. When `/_kigumi/nav` answers `401` and `login` is set, the shell redirects there with `?next=` set to the current page. When `/_kigumi/me` or `/_kigumi/nav` is unavailable, the shell shows a banner and the page itself still works.

**Settings** gathers a person's own pages, with its sections down the side (a row of tabs below 768 px):

- **General**, the shell's `<mount>/settings`: who they are (name, email, ref, groups, a link to their profile), their theme and their time zone, saved as they change them.
- The `ui.menu` links plugins add in the `account` section (the default), such as Notifications and API tokens, in their order. Settings draws its sections beside a page at or below one of their paths, the deepest marked, so a section's own tabs keep them; an administration or help link of the user menu that is closer wins, so `/tokens/all` is not part of API tokens. An administrator's page elsewhere under a section says so with `<kigumi-shell admin>`, as the notifications plugin's `/admin/` pages do. To add a section, add an `account` menu link: nothing else is needed, and the page needs no change.
- **Signed-in devices**, `sessions`, when core keeps sessions.

A page links Settings with a hidden `<a data-k-settings hidden>`: the shell points it at `settings` and shows it for a signed-in person, as the catalog does on their own User page. Guests and service accounts have no Settings. With an older core, whose `/_kigumi/me` has no `settings`, the user menu lists Signed-in devices and the account links itself, as before.

Plugins add icons to the top bar with `ui.header` in their manifest; `/_kigumi/me` lists those the user may see as `header`, and the shell draws them for signed-in users, left of the user menu, in the order of the `header` config key when it is set. An item is a link to its page, unless its `panel` names a capability the shell knows. Today that is `inbox.v1`: the item becomes a bell with a badge of unread notifications (polled each minute while the tab is visible) and a dropdown of the latest, each with when, who sent it and the group it came through (its `reason`), to open (marking it read), mark read or dismiss, plus Mark all read and a link to the whole inbox. New notifications pop up in a corner as the user chose (`popups` in the inbox answer: `urgent`, danger only, when left out; `all`; `off`): unread ones sent in the last 10 minutes that no tab has popped up yet (kept in `localStorage`), while the tab is visible, several as one pop-up. A pop-up links to the notification (opening it marks it read), or to the inbox for several, and stays while pointed at or focused. When the user turned desktop notifications on in this browser (`desktopNotifications`), what would pop up shows instead as the browser's own notification while kigumi tabs are open but none is in view, that is visible and focused, so a window behind another app counts as out of view: hidden tabs keep polling then, a tab in view says so in `localStorage` (`kigumi.inbox-in-view`) so the others leave the news to its pop-ups, and tabs decide under a Web Lock (`kigumi.inbox-popups`) so each shows once. It shows the notification's title and body (the first 200 characters), or how many for several. Clicking one brings the tab forward and opens the notification, marking it read, or the inbox. Nothing shows with every kigumi tab closed: there is no Web Push. When `inbox.v1` answers `404` or `403` the bell is the plain link. After the bell changes the inbox it fires `kigumi:inbox-changed` on `document` with `detail.source` `"shell"`; a page that changes the inbox fires the same event with its own source, and the bell reloads for any source but `"shell"`.

## `<kigumi-picker>`

`shell.js` loads `picker.js`, which defines `<kigumi-picker>`: it suggests values as one types in the `<input>` it wraps, from a [`picker.v1`](../../../kigumi/spec/capabilities/picker.v1/openapi.yml) picker, named one of two ways (the [Pickers guide](../../guides/pickers.md) has more examples, how to write a provider and who checks what):

- `name` asks for a named picker, such as `user` or `group`, which `kigumi.yml` maps to a picker and its parameters (`pickers`, served at `GET /_kigumi/pickers`; `user`, `group` and `serviceaccount` default to the catalog's entity picker). The operator decides what answers, so use a name for a role many pages share. The element takes no parameters then: the name may point at another plugin, whose parameters differ.
- `source` names the picker as `<plugin>/<id>`, and the element's other attributes are its parameters (comma-separated for several values). Use it for a field of its own, such as production services of one team. Renaming the plugin changes the source.

Set one, not both; an unknown name gives no suggestions. Suggestions are only what the user may see, as the providing plugin decides; with the plugin access check on, the user must also be allowed that plugin.

```html
<kigumi-picker name="user"><input name="approver" placeholder="Find a user"></kigumi-picker>
<kigumi-picker source="catalog/entity" kind="User,Group"><input name="owner" placeholder="Find an owner"></kigumi-picker>
<kigumi-picker source="catalog/entity" kind="Component" owner="group:default/team-a" type="service" multiple max="5" required><input name="services"></kigumi-picker>
```

The element's own attributes are these; any other attribute (but `data-*`, `aria-*` and the usual global ones) is a parameter of the picker.

| Attribute | Meaning |
|---|---|
| `name` | A named picker, as above |
| `source` | A picker as `<plugin>/<id>`, as above |
| `multiple` | Choose several: the chosen ones show as chips |
| `max` | Most values when `multiple`, 10 by default, at most 50 |
| `min` | Fewest values when `multiple`; the form does not submit with fewer |
| `required` | At least one value; with `multiple` the form checks it, with one value the input is `required` |
| `placeholder` | The box's hint, while nothing is chosen |
| `value` | The value to start with, comma-separated when `multiple` (the input's own `value` does as well); the picker names each one for the user |
| `allow-custom` | With `multiple`, take what is typed (on `Enter`, `,` or leaving the box) when it is not a suggestion. With one value the input always takes what is typed |
| `disabled` | The box does not take input and the values are not sent |
| `readonly` | The values show, and cannot be changed |
| `limit` | How many suggestions per page, 8 by default, at most 50 |
| `depends` | The names of other controls in the same form (or the page, outside a form), space-separated, whose values narrow what this picker offers, such as `TEAM` for the services of the team chosen there; see [Dependent pickers](#dependent-pickers) |

### Value

The input you wrap holds the value, so a form, a `FormData` or `input.value` reads one string.

- One value: the input stays a plain input holding the value. One can type a value, and without the picker (unknown name, `403`, `404`) or before the script runs it is just a text field. Picking one puts its value in the input. While the box has no focus, the value's name is drawn over it, such as `Bob` for `user:default/bob`, from the pick or, for a value the page or the URL set, from the picker's `lookup`; one that does not exist or the user may not see is marked missing. The input keeps the value, so forms send the ref; focusing the box shows it to edit. What the user typed is shown as typed.
- `multiple`: the input becomes `type="hidden"` and holds the values comma-separated, such as `user:default/ana,user:default/bo`; a value never holds a comma, so one string is enough. A text box takes its place on the page, with the input's `id`, `aria-label`, `placeholder` and classes, so a `<label for>` still names it. `element.value` reads and sets the same string.

The value is only what the user chose: **the server that takes it checks every value again**, as the user, whatever the picker offered, because a browser can send anything. A value the user may not see, or that is gone, shows as a chip marked "missing" and is sent unless the user removes it.

### What the user gets

- Suggestions open when the box gets the focus, with nothing typed: the user's starred ones, then the ones the user chose before, then the picker's first suggestions. They update as one types (after a short pause) and are listed under the `group` they name, with the typed words marked.
- Rows a provider marks `starred` (the catalog's entity picker marks the user's [starred entities](../../catalog/README.md#starred-entities), and lists them first) come first, under Starred, in the order the provider gave them; a value among them is not listed again, under Recent or its group.
- A suggestion may carry badges (always text, with a tone), a count of problems, and facts and a link that show in a card below the list for the marked one: the same card as [`<kigumi-entity-ref>`](#kigumi-entity-ref)'s. One that has a `disabled` reason is listed, with the reason, and cannot be picked; a value kept in the box that `lookup` marks `disabled` shows as not allowed, with the reason on hover. One marked `limited`, which the user may only find, not read, is tagged "Limited" as a row, in its card, as a chip and as a kept value's label, and may be picked. A group that names a built-in kind (User, Group, Component, System and so on) gets that kind's icon.
- When the picker has more, the last row is "Load more".
- With `multiple` the chosen values are chips. `Backspace` in an empty box removes the last; `←` from an empty box goes to the chips, `←` and `→` move between them, `Delete` removes the one with the focus, and each has a button to remove it. Picking leaves the list open and offers the rest; a value removed is offered again.
- `↑` and `↓` mark a suggestion, `Enter` picks it (and does not submit the form), `Escape` closes the list. The control is a combobox in the ARIA authoring practices' sense, and says how many suggestions there are, and what was added or removed, in a live region.
- Recents are values the user picked from this picker with these parameters, kept in the browser's `localStorage` per user (at most 8, values only, never labels) and named again through the picker's lookup. They are a convenience of that browser: they are not kept when the user is not known, or when storage is blocked.
- A value that is in the input before the user does anything, or that the page sets, is named through `lookup` when the picker has it, and shown as it is when it does not (`404`).
- With `multiple`, `required`, `min` and `max` are checked by the browser's own form validation.

Events:

- `input` and `change` on the wrapped input, as typing would fire them; the `input` from a pick has `detail.kigumiPick: true`.
- `kigumi:pick` on the element, with `{value, label, description?}`.
- `kigumi:remove` on the element, with `{value}`.

They bubble and are in the Events table below. `kigumi:pick` and `kigumi:remove` fire only for what the user did, not for `value` set by the page.

### Several sources in one field

A picker takes several sources as `<kigumi-picker-source>` children, and then has no `name` or `source` of its own (if it does, the children win and the console warns). A child has `source` or `name`, as the picker would, its source's parameters as its other attributes, and `label`, the heading for its rows that have no `group` and what the field calls it when it fails (`name`, `source` and `label` are the child's own, never parameters). The [Pickers guide](../../guides/pickers.md#several-sources-in-one-field) has an example.

- All sources are asked at once with the same text, each with its own parameters and cursor, and within 5 seconds. The rows come in the order the sources are written, each source's rows in the order it gave them, under their `group`, else the child's `label`.
- A source that fails, times out, or answers `403` or `404` shows a line "`<label>` is unavailable" at its place, which cannot be picked and is said in the live region; the others still show. A source's `notice` shows in its place when it has no rows. "Load more" asks every source that has a next page.
- Values are the providers' strings, so sources can collide. The picker remembers which source it showed or picked a value from, and names a value through every source's `lookup`: the first in the order written that does not say missing wins; missing only when all that answered say it. Recents are kept for the whole set of sources, sorted, not by the order written.
- The children are read when the element is connected; changing them later changes nothing. In a sandboxed extension's `kit` mode the page's copy of the picker gets its `<kigumi-picker-source>` children too, with their attributes.

### Dependent pickers

With `depends="TEAM ENV"` the picker sends the current value of the controls named `TEAM` and `ENV` with every request, suggest and lookup alike, as repeated `values=NAME=value` parameters (`values=ENV=` for an empty one or one that is not there), read when the request is made from the closest `<form>`, or the document outside one. A [`picker.v1`](../../../kigumi/spec/capabilities/picker.v1/openapi.yml) picker that declares a `values` parameter narrows its answer by them (the workflows plugin's `field` picker does, for a Workflow's `where`); one that does not rejects the parameter, so use `depends` only with one that does. Recents stay per the picker's own parameters, and are looked up with the current values, so one no longer offered is dropped.

When the value of a control it depends on changes (`input` or `change`, after a short pause), the picker asks again about what is chosen: values that come back missing or not allowed are removed, `input`, `change` and `kigumi:remove` fire for them, and the live region says, for example, "Removed Payments API: no longer offered". A box that has the focus then searches again.

A suggest answer may carry a `notice`, a sentence such as "Choose Team first": the list shows it in place of rows, and the live region says it.

```html
<form>
  <kigumi-picker source="workflows/field" workflow="workflow:default/restart-service" field="TEAM"><input name="TEAM"></kigumi-picker>
  <kigumi-picker source="workflows/field" workflow="workflow:default/restart-service" field="SERVICE" depends="TEAM"><input name="SERVICE"></kigumi-picker>
</form>
```

### In sandboxed extensions

An extension of the [catalog's entity pages](../../catalog/docs/entity-pages.md) runs in a sandboxed frame with no origin of its own: no cookies, no storage, and an icon sprite it cannot draw from another origin. `<kigumi-picker>` works there all the same, by the mode the extension runs in:

- `kit`: the page draws the element, so `<kigumi-picker>` is the page's own and works as above. The extension sees the value change on its input (`input` and `change`, and the input's `value`) and the focus move (`focusin`, `focusout`), and nothing else of it: no suggestions, no `kigumi:pick` or `kigumi:remove`, and not the picker's keys and clicks.
- `frame` (and a dialog an extension opens): the picker runs in the frame. The page makes its `picker.v1` calls and the named pickers request as the user and answers the frame with the status and text, and keeps the recents, so the picker is the same as on a page and the extension also sees its events.

`configurePicker` in `picker.js` is how the sandbox hands the frame's picker those means (a transport for the calls, the user, the recents and the icon sprite). Only the sandbox calls it: a plugin page does not.

### Adding a picker

Any plugin can add pickers by providing [`picker.v1`](../../../kigumi/spec/capabilities/picker.v1/openapi.yml), such as `github/repos` for a plugin named `github`: list them, answer `suggest` (empty `q` for the first suggestions, `nextCursor` to page) and, if you can, `lookup` so stored values show with their labels. Answer only what the calling user may see, and give each suggestion the `group`, `badges`, `detail`, `href` and `disabled` that help the user choose. The element then works with it as `source="github/repos"`, or under a `name` the operator maps to it. Nothing else is needed on the page.

## `pager.js`

A list too long for one page gets the kit's pager, under the list (and above it too, when the page is long):

```
Showing 51–75 of 307    Rows [25]    ‹  1  2  [3]  4  5  …  13  ›
```

Use it rather than a "Load more" button: one sees where one is, can go to any page, and the page stays as long as it was. For an API that can skip to a page, such as with an offset:

```js
import { pager } from "/_kigumi/ui/pager.js";

async function show(page) {
  const answer = await get(`/things?limit=${size}&offset=${(page - 1) * size}`);
  list.replaceChildren(table(answer.items), pager({
    page, pages: Math.ceil(answer.total / size), start: (page - 1) * size, count: answer.items.length,
    total: answer.total, size, label: "Pages of things",
    on: { page: show, size: (n) => { size = n; show(1); } },
  }));
}
```

- `pager(options)` answers a `<nav class="k-pager">`, plain markup with kit classes, so it works on a plugin page and in an entity page's sandboxed extension alike.
- The range reads "Showing 101–200 of 1,234". With `capped: true` the total is a floor ("of 10,000+"); without `total` it reads "Showing 101–200".
- The pages: every one up to 7, else the first, the last and those around the current one, with "…" for the rest (`.k-pager-pages`, `.k-pager-gap`). The current page is marked `aria-current="page"`. ‹ and › that lead nowhere are disabled, not hidden.
- With `more: true` pages past `pages` are not known yet, so "…" follows the last and › stays enabled: for a capped total, or an API that only answers a cursor to the next page.
- With `on.size`, a select offers the rows per page (`SIZES`: 25, 50, 100, 200).
- `Cursors` keeps the pages seen of a cursor API: `cursor(p)` to ask for page `p`, `shown(p, count, next)` with the answer, then `start()`, `page`, `pages` and `more` for the pager.
- `new Cursors(key)` also keeps them in the browser's history entry, so a reload or Back shows the same page: a cursor cannot be skipped to, and the address would not hold them. Make the key of the list and its filters, such as `"runs?" + query`, so changed filters start at page 1. Show `seen.page` first.
- Keep the page and its size in the address for an offset API (`?page=3&limit=100`), so a link or a reload shows the same page.

```js
const seen = new Cursors(`runs?${filters}`);
async function show(page) {
  const answer = await get(`/runs?limit=${size}&cursor=${seen.cursor(page)}`);
  seen.shown(page, answer.items.length, answer.nextCursor);
  list.replaceChildren(table(answer.items), pager({
    page, pages: seen.pages, more: seen.more, start: seen.start(), count: answer.items.length,
    on: { page: show },
  }));
}
```

A page made on the server draws the same pager with the Go SDK's [`pager`](../../sdk/README.md#pager) package: pages are links (`.k-pager-link`, a `span` with `aria-disabled="true"` for a ‹ or › that leads nowhere), so a page can be bookmarked and read without JavaScript.

A list that comes whole, such as an inbox, is paged in the page the same way, `total` its length. Lists that stay whole are those a pager would not help: the bell's panel (the latest few, then a link to all), a picker's suggestions, a run's logs (they stream) and the event hub's live tail. A test fails on a plugin page that pages its list with words of its own, such as "Load more".

## `time.js`

Pages show times in the person's zone: the one they chose in **Settings** (General), else the browser's. Format every time with `time.js`, never with a bare `Intl.DateTimeFormat` or `toLocaleString()`, so a page never mixes zones:

```js
import { format, formatDate, formatter, timeZone } from "/_kigumi/ui/time.js";

format(run.startedAt);                    // "Jan 19, 2027, 9:00 AM GMT+1": date, time and zone
formatDate(token.expiresAt);              // "Jan 19, 2027"
const dtf = formatter({ dateStyle: "medium", timeStyle: "short" });
dtf.format(new Date(run.finishedAt));     // the same options, in the person's zone
```

- `timeZone` is the zone pages use; `chosen` is the person's choice (`""` for automatic) and `browser` the browser's.
- `formatter(opts)` is an `Intl.DateTimeFormat` with `timeZone` set, one per set of options. `formatterIn(zone, opts)` formats in another zone, such as a schedule's own; it answers `null` for a zone the browser doesn't know.
- `zoneName()` is the zone's short name now, such as `JST`, for labels like "Times in Asia/Tokyo (JST)".
- For a time people type: `toInput(date)` fills an `<input type="datetime-local">` in `timeZone`, and `fromInput(value)` reads one back as the moment it is. Send it as UTC (`toISOString()`), and label the field with the zone.
- For calendar-day math: `wall(date)` is the clock in the zone as a `Date` whose UTC fields hold it, so adding days never trips on summer time; `unwall(w)` turns it back into a moment.
- An entity page's extension gets `timeZone` in its `kigumi` context. Use it in a sandboxed frame, which keeps no choice of its own: `formatterIn(kigumi.timeZone, opts)`.
- The shell reloads the page when the person changes their zone, so formatters made when a module loads stay right.

`TestTimeText` fails on a page that formats a time another way.

## `highlight.js`

Data a page shows as code, JSON or YAML, is highlighted in the kit's colours, as the docs plugin highlights code in Markdown:

```js
import { highlight } from "/_kigumi/ui/highlight.js";

code.replaceChildren(highlight(JSON.stringify(value, null, 2), "json"));
```

- `highlight(code, lang)` answers a fragment of text and `<span class="k-hl-…">` (keys `attribute`, strings `string`, numbers `number`, `true`, `false` and `null` `constant`, YAML comments `comment` and `---` `keyword`). Text is set as text, never as markup, so any content is safe, and the spans are plain markup an entity page's sandboxed extension may draw.
- `lang` is `json` or `yaml`; anything else, or more than 128 KiB (`MAX`), stays plain.
- A server-rendered page marks its code instead: `shell.js` highlights each `<code data-k-highlight="json">` (or `yaml`) when the page loads. `highlightAll(root)` does it for code a script adds later.
- Copying the code (`data-k-copy`) copies its text, without the spans.

## `<kigumi-entity-ref>`

`picker.js` also defines `<kigumi-entity-ref>`, which shows a card about the entity it names, the picker's preview card, wherever a page shows an entity ref: the catalog's Related card and dependencies, the workflows plugin's runs. Wrap the ref as the page shows it, a link or text:

```html
<kigumi-entity-ref ref="component:default/payments"><a href="/catalog/component/default/payments">payments</a></kigumi-entity-ref>
```

| Attribute | Meaning |
|---|---|
| `ref` | The entity's ref in full, `kind:namespace/name` |
| `source` | The [`picker.v1`](../../../kigumi/spec/capabilities/picker.v1/openapi.yml) picker that names it, `<plugin>/<id>`; default `catalog/entity`, the catalog's entity picker (set it when the catalog plugin has another name) |

- The card shows when the pointer rests on the element, or at once when the focus is in it (on the link it wraps), and hides when both leave or on `Escape`; the pointer can move onto it. It is a tooltip (`role="tooltip"`) that the focused link is described by. It has the entity's name, ref, badges (kind, tier, lifecycle) and facts (owner, system, environment, description), and an Open link when the element wraps no link.
- What it shows is the picker's `lookup` for the ref, asked as the user when first wanted and kept for the page, so it shows only what the user may read. For an entity they may not read, one that is gone, or no answer, there is no card and no error: the page's content is all there is.
- In a sandboxed extension's `kit` mode the page draws the element as its own, so the card works there and the extension sees nothing of it.

## Events

The events kigumi's pages fire for plugin code, all as `CustomEvent`s with their data in `detail`. A test in ui-shell fails when a page fires a `kigumi:` event this table does not have.

| Event | Fired on | When | `detail` | Bubbles |
|---|---|---|---|---|
| `kigumi:pick` | `<kigumi-picker>` | A suggestion is picked, after `input` and `change` on its `<input>` | `{value, label, description?}` | yes |
| `kigumi:remove` | `<kigumi-picker>` | A chosen value is removed (`multiple`), after `input` and `change` on its `<input>` | `{value}` | yes |
| `kigumi:inbox-changed` | `document` | The inbox changed: the shell's bell fires it, and so does any page that changes the inbox, such as the notifications page; reload unless `source` is your own | `{source}`, who changed it, such as `"shell"` or `"notifications"` | no |
| `kigumi:theme` | An entity tab's or card's element ([`catalog-entity-ui.v1`](../../../kigumi/spec/capabilities/catalog-entity-ui.v1/openapi.yml)) | The page's theme changed | `{theme}`, `light` or `dark` | no |
| `kigumi:viewport` | An entity tab's or card's element ([`catalog-entity-ui.v1`](../../../kigumi/spec/capabilities/catalog-entity-ui.v1/openapi.yml)) | The part of the element in view changed | `{viewport: {top, height}}` | no |

The catalog's sandbox frame and the page that holds it also pass `kigumi:ready` and `kigumi:init` between them as `postMessage`s: they are its own, and no plugin sends or receives them.

## Badges

A sidebar entry with a `badge` in `/_kigumi/nav` (`plugin/id`: the plugin's own, `ui.nav.badge`, or the one kigumi.yml's `plugins[].nav.badge` gives) shows that [badge.v1](../../../kigumi/docs/plugin-development.md#badges) badge beside its label: a count (more than 99 as 99+) or a short word, in its tone, its label as the tooltip and read out after the entry's name; in the rail, a dot on the icon. A top bar item with a `badge` in `/_kigumi/me`'s `header` (the plugin's own, `ui.header[].badge`) shows it on its icon, filled in its tone: so the notifications bell shows the unread count its plugin serves as a badge, while its dropdown stays `inbox.v1`'s (a bell whose plugin serves no badge shows the inbox's unread count, as before). The shell asks each provider once, after drawing the sidebar and top bar, as the user, and shows nothing from one that fails or takes over a second. It asks again a second after a live event about the user (the subject of `badge.changed.v1` too) and after a relist, and every 5 minutes while events arrive, every minute while not.

Other pages draw badges with the same code: `/_kigumi/ui/badges.js` exports `Badges`, which keeps the badges of the links under an element, each named by `data-badge="plugin/id"`, about an entity or the user:

```js
const { Badges } = await import("/_kigumi/ui/badges.js");
new Badges(document.querySelector("kigumi-shell")?.events).show(tabs, "component:default/api", true); // entity badges
```

Each is appended to its link as `<span class="k-badge k-tone-<tone>" data-k-badge title="<label>">`, so `kit.css` styles it. `element(badge)` draws one and `view(badge)` says what it shows, null for a malformed one.

## Navigation

Every link is a normal full page load; the shell only makes it look smooth:

- **Chrome from cache.** The last `/_kigumi/me` and `/_kigumi/nav` answers are kept in `sessionStorage` under `kigumi.shell.v1` as `{me, nav}` (the user's name, email, groups, the login paths (`logins`, `login`), the logout path and the nav items; per tab, gone when the tab closes). On the next page the top bar and sidebar are drawn from it at once, then redrawn only if the fresh answers differ. The cache is cleared on Sign out, on any `bare` page (the login page), when a fresh `me` shows another user or no user, and when `me` or `nav` answers `401`. `user` and `nav` on the element always resolve to the fresh answers. The banner shows only when there is nothing usable: a fresh request failed and the cache has no valid copy.
- **No layout shift.** Until `shell.js` defines the element, `kit.css` reserves the top bar, sidebar and content padding (`kigumi-shell:not(:defined)`, with a `bare` variant), using the `--k-shell-bar`, `--k-shell-side` and `--k-shell-max` tokens the chrome also uses.
- **View transitions.** `kit.css` opts into cross-document view transitions (`@view-transition`), unless the user prefers reduced motion. The content cross-fades for 150 ms; the top bar and the desktop sidebar (exposed as `::part(header)` and `::part(nav)`) keep their place. Browsers without support navigate as before.
- **Hover prefetch.** Outside `bare` mode the shell adds Speculation Rules that prefetch same-origin links on hover (`eagerness: "moderate"`), except `/_kigumi`, `/api` and every auth provider's mount (the first segment of each `logins[].href` and of `logout`), each with everything below it, and the `login` page itself. Only the exact `login` path is skipped, since it may be the chooser under the shell's own mount (`/home/login`), and `/home` must stay prefetchable. Skipped where the browser does not support them or when `/_kigumi/me` could not be read. Prefetching issues ordinary `GET` requests for pages the user may never open, so plugin pages must not change state on `GET`.
- **Browser telemetry.** With core's [`telemetry.browser`](../../../kigumi/docs/operations.md#browser-telemetry) on, the shell loads `/_kigumi/ui/telemetry.js` on every page, a plugin's too, so a plugin page needs nothing of its own. It reports the page load, its web vitals and its uncaught errors and rejected promises (the message and stack), counted under the plugin whose mount the page is on. On a sampled page load it also wraps `window.fetch`: each same-origin call carries `traceparent` and becomes a span, so a plugin built with the SDK continues the trace; `XMLHttpRequest` is not traced. Core cuts each URL's query and fragment, but keeps its path, and keeps error messages: never put a secret or someone's personal data in a page's path or in an error a page throws. Nothing loads for a browser that sends Global Privacy Control, and a failure in telemetry never breaks the page.

## Icons

<!-- icons: made by go test -update from web/icons.svg -->
Icons a plugin may name (`spec.Icons` in kigumi's spec module), for `ui.nav.icon`, an auth plugin's `icon`, an entity link's `icon` and a kind's `x-kigumi-icon`. On a nav item an unknown name shows the label's first letter; an auth plugin, the entity contract and a kind's schema reject it.

| Icon | Name | Icon | Name | Icon | Name |
|---|---|---|---|---|---|
| ![home](icons/home.svg) | `home` | ![list](icons/list.svg) | `list` | ![shield](icons/shield.svg) | `shield` |
| ![users](icons/users.svg) | `users` | ![user](icons/user.svg) | `user` | ![settings](icons/settings.svg) | `settings` |
| ![box](icons/box.svg) | `box` | ![book](icons/book.svg) | `book` | ![code](icons/code.svg) | `code` |
| ![database](icons/database.svg) | `database` | ![git-branch](icons/git-branch.svg) | `git-branch` | ![rocket](icons/rocket.svg) | `rocket` |
| ![chart](icons/chart.svg) | `chart` | ![key](icons/key.svg) | `key` | ![lock](icons/lock.svg) | `lock` |
| ![search](icons/search.svg) | `search` | ![server](icons/server.svg) | `server` | ![cloud](icons/cloud.svg) | `cloud` |
| ![file](icons/file.svg) | `file` | ![layers](icons/layers.svg) | `layers` | ![bell](icons/bell.svg) | `bell` |
| ![calendar](icons/calendar.svg) | `calendar` | ![link](icons/link.svg) | `link` | ![check](icons/check.svg) | `check` |
| ![webhook](icons/webhook.svg) | `webhook` | ![wand](icons/wand.svg) | `wand` | ![clipboard-check](icons/clipboard-check.svg) | `clipboard-check` |

Pages may also use these, which are not nav icons, as `<svg><use href="/_kigumi/ui/icons.svg#i-more"/></svg>`:

| Icon | Name | For |
|---|---|---|
| ![more](icons/more.svg) | `more` | More actions, a menu |
| ![edit](icons/edit.svg) | `edit` | Edit |
| ![copy](icons/copy.svg) | `copy` | Copy to the clipboard |
| ![download](icons/download.svg) | `download` | Download |
| ![external](icons/external.svg) | `external` | Opens outside, in a new tab |
| ![x](icons/x.svg) | `x` | Close, deny or remove |
| ![alert](icons/alert.svg) | `alert` | A warning |
| ![star](icons/star.svg) | `star` | Star, or starred |
| ![braces](icons/braces.svg) | `braces` | Code or data, such as JSON |
| ![terminal](icons/terminal.svg) | `terminal` | A command line or command-line tool |
| ![monitor](icons/monitor.svg) | `monitor` | A computer or device |
| ![globe](icons/globe.svg) | `globe` | An address on the network, or the web |
| ![clock](icons/clock.svg) | `clock` | When, or time left |

The icons are [Lucide](https://lucide.dev)'s, under the ISC licence, in `web/LICENSE-icons`.
<!-- /icons -->

## Served files

`GET|HEAD /_kigumi/cap/ui.v1/{kit.css,shell.js,picker.js,pager.js,time.js,highlight.js,popups.js,badges.js,tabs.js,icons.svg,inter.woff2,jetbrains-mono.woff2}`, plus `logo`, `logo-dark` and `favicon` when configured (with the type found in the file), each with a strong `ETag`; a matching `If-None-Match` gives `304`. The fonts are sent with `Cache-Control: public, max-age=604800`, the rest with `no-cache`. A page whose CSP sets `default-src` needs `font-src 'self'`.
