# Build plugin pages

Your pages get kigumi's look, sidebar and top bar from the shell. You write plain HTML.

| You want to | Read |
|---|---|
| Lay out a page: cards, tabs, dialogs, colours | [Styles](styles.md) |
| Suggest values in a form field | [Pickers](../../guides/pickers.md) |
| Know what the shell does by itself | [What the shell does](shell.md) |
| Change the colours and logo | [Branding](branding.md) |

## Start a page

Add these three tags:

```html
<link rel="stylesheet" href="/_kigumi/ui/kit.css">
<script type="module" blocking="render" src="/_kigumi/ui/shell.js"></script>
<kigumi-shell>
  ...the plugin's page...
</kigumi-shell>
```

Keep `blocking="render"`. The browser then waits for the shell, so the top bar and sidebar are there from the first paint.

If your page has a Content-Security-Policy with `default-src`, it also needs `font-src 'self'`.

`<kigumi-shell>` takes these attributes:

| Attribute | What it does |
|---|---|
| `tone="danger"` | Colours the top bar: `info`, `ok`, `warning` or `danger`. For example, to show that an entity is in production. |
| `admin` | Marks an administrator's page. It is then never shown as part of the person's [Settings](shell.md#settings). |
| `bare` | Only the title and theme button, with the page in a card. For [sign-in pages](#sign-in-pages). |

**Never change anything on a `GET`.** The shell loads links ahead when people point at them.

## Use the shell from a script

```html
<script type="module">
  await customElements.whenDefined("kigumi-shell");
  const shell = document.querySelector("kigumi-shell");
  const user = await shell.user;
  shell.notify(user ? `Hello, ${user.name ?? user.sub}` : "Not signed in", "ok");
</script>
```

| Member | What it is |
|---|---|
| `user` | A promise of `{sub, name?, email?, groups, guest}`. `null` without a user. |
| `nav` | A promise of the sidebar's items, `[{label, icon, order, path}]`. |
| `notify(message, level)` | Shows a message for 5 seconds. `level` is `info` (the default), `ok`, `warning` or `error`. |
| `confirm({...})` | [Asks a question](#ask-before-you-act). |
| `events` | [Live events](#live-events). |
| `theme` | `"system"`, `"light"` or `"dark"`. You can set it. |
| `savePreferences({...})` | Saves the person's `timezone` or `theme`. |
| `desktopNotifications` | Turns the browser's own notifications on or off. |

`user` and `nav` don't fail. When core can't answer, they give `null` and `[]`, as they do with `bare`.

An operator can run an older shell. Check that a newer member is there before you use it: `confirm`, `events`, `savePreferences` and `desktopNotifications`.

### Ask before you act

```js
if (await shell.confirm({title: "Delete this token?", message: "Scripts that use it stop working.", confirm: "Delete", tone: "danger"})) {
  // delete it
}
```

`confirm` is the text of the button, `OK` by default. The answer is `true` when the person agrees and `false` for Cancel or `Escape`. `tone: "danger"` colours the button, and puts the focus on Cancel.

With `checkbox: {label, checked}` you ask one more thing. The answer is then `{confirmed, checked}`. An older shell gives a boolean.

### Live events

Hear when something changed, rather than asking all the time:

```js
const stop = shell.events.on("notifications.inbox.changed.v1", () => reload());
shell.events.on("status", ({ live }) => console.log(live ? "live" : "not live"));
```

You hear [events for browsers](../../../kigumi/docs/plugins/events.md#events-for-browsers) that name the user or one of their groups. They come without data, so load the page's data again as usual. `"*"` hears every type. `on` gives you a function that stops it.

- **You can get `{type: "relist", relist: true}`,** whatever you listen to. Events could have been missed, so reload what you show.
- **Keep a slow poll,** such as every 5 minutes while `shell.events.live` is true, and every minute while it isn't.

One tab holds the stream for the whole browser, and another takes over when it closes. A dropped stream comes back by itself. If core refuses it, the shell tries again after 30 seconds, and at most every 5 minutes.

### Preferences and notifications

- **`savePreferences(change)`** changes only the fields you give. `""` clears one. It gives the saved preferences, and fails with the reason, such as when core keeps no sessions. When the time zone changed, the page reloads.
- **`theme`** is kept in the browser. For a signed-in person, core keeps it too, so their other browsers follow. A message tells them when that fails.
- **`desktopNotifications.state`** is `"on"`, `"off"`, `"denied"` (the browser blocks them) or `"unsupported"`. Call `enable()` from a click: the browser asks for permission. `disable()` turns them off.

## `<kigumi-picker>`

Suggests values as people type:

```html
<kigumi-picker name="user"><input name="approver" placeholder="Find a user"></kigumi-picker>
```

The shell loads it for you. [Pickers](../../guides/pickers.md) has its [attributes](../../guides/pickers.md#attributes), the pickers there are, and how to [write your own](../../guides/writing-pickers.md).

## `<kigumi-entity-ref>`

Wrap an entity's ref, and people see a card about it when they point at it or focus it:

```html
<kigumi-entity-ref ref="component:default/payments"><a href="/catalog/component/default/payments">payments</a></kigumi-entity-ref>
```

| Attribute | Meaning |
|---|---|
| `ref` | The entity's full ref, `kind:namespace/name`. |
| `source` | The picker that names it, as `<plugin>/<id>`. Default `catalog/entity`. Set it when the catalog has another name. |

The card shows the entity's name, badges and facts, such as its owner. It has an Open link when you wrap plain text. `Escape` closes it.

People see only what they can read. For any other entity, or one that is gone, no card shows. Your page's own text is all there is, so make it say enough.

It also works in a sandboxed extension. In `kit` mode the page draws it.

## Pages of a list

Put a pager under a list that is too long for one page. Don't use a "Load more" button: a test fails on one.

```
Showing 51–75 of 307    Rows [25]    ‹  1  2  [3]  4  5  …  13  ›
```

### `pager.js`

For an API that can skip to a page:

```js
import { pager } from "/_kigumi/ui/pager.js";

let size = 25;
async function show(page) {
  const answer = await get(`/things?limit=${size}&offset=${(page - 1) * size}`);
  list.replaceChildren(table(answer.items), pager({
    page, pages: Math.ceil(answer.total / size), start: (page - 1) * size, count: answer.items.length,
    total: answer.total, size, label: "Pages of things",
    on: { page: show, size: (n) => { size = n; show(1); } },
  }));
}
```

Keep the page and size in the address, such as `?page=3&limit=100`. A link or a reload then shows the same page.

| Option | Meaning |
|---|---|
| `total` | How many there are. Leave it out when you don't know. |
| `capped` | `true`: there are at least `total`, shown as "of 10,000+". |
| `more` | `true`: there are pages after `pages`. |
| `on.size` | Lets people choose 25, 50, 100 or 200 rows. |

For an API that gives a cursor to the next page, let `Cursors` remember the way:

```js
import { Cursors, pager } from "/_kigumi/ui/pager.js";

const seen = new Cursors(`runs?${filters}`);
async function show(page) {
  const answer = await get(`/runs?limit=${size}&cursor=${seen.cursor(page)}`);
  seen.shown(page, answer.items.length, answer.nextCursor);
  list.replaceChildren(table(answer.items), pager({
    page, pages: seen.pages, more: seen.more, start: seen.start(), count: answer.items.length,
    on: { page: show },
  }));
}
show(seen.page);
```

The key names the list and its filters. With it, a reload or Back shows the same page, and new filters start at page 1.

- **A page made on the server** draws the same pager with the Go SDK's [`pager`](../../sdk/docs/providing.md#pager).
- **A list you have whole** is paged the same way, with its length as `total`.
- **Some lists need none:** the latest few with a link to all, a picker's suggestions, a run's logs or a live stream.

## Draw a page again

### `redraw.js`

When a tab, a filter or a timer changes what your page shows, replace its content with `redraw`:

```js
import { redraw } from "/_kigumi/ui/redraw.js";

redraw(page, filters(d), summary(d), list(d));
```

It is like `replaceChildren`, but people keep their place:

- **The page stays scrolled where it was,** also when the new content is shorter.
- **The keyboard's focus stays.** Give links that you draw again, such as tabs, a `data-keep` that is the same each time. An `id` or `aria-label` works too.

## Charts

### `bar.js`

Draws a [`.k-bar`](styles.md#bars-and-hints), with a hint on each part:

```js
import { shareBar, standOut } from "/_kigumi/ui/bar.js";
box.append(shareBar([
  { at: "gold", word: "Gold", count: 3, cls: "k-color-gold", pick: () => show("gold") },
  { at: "bronze", word: "Bronze", count: 1, cls: "k-color-bronze", pick: () => show("bronze") },
], { large: true }));
standOut(page);
```

- **`pick`** runs when someone clicks the part, which then has the class `.k-pick` and a pointer cursor. A bar can't be used with a keyboard, so put the same choices beside it as links in a `.k-counts`.
- **`standOut(root)`** fades the others while people point at one. Give the links in the `.k-counts` the same `data-at` as the parts. The link with `aria-current` is the one chosen: the bars keep showing it after people point elsewhere. Call `standOut` once for the page, also when you draw the page again. It sets `.k-out` on each group and `.k-on` on the one that stands out.

### `chart.js`

A line for each number that changes from day to day:

```js
import { lineChart } from "/_kigumi/ui/chart.js";

box.replaceChildren(lineChart({
  label: "Deployments",
  points: [
    { day: "2027-03-01", good: 12, failed: 1 },
    { day: "2027-03-02", good: 9, failed: 0 },
  ],
  series: [
    { key: "good", name: "Succeeded", cls: "k-tone-ok" },
    { key: "failed", name: "Failed", cls: "k-tone-danger" },
  ],
}));
```

Give it a point for every day, the oldest first. `cls` is a [tone or a named colour](styles.md#text-and-badges). People can point at a day to read it, use the arrow keys, or open the same numbers as a table.

Use few lines, the most important first: it is on top where lines meet. It draws `.k-chart` with its parts: `.k-chart-legend`, `.k-chart-plot`, `.k-chart-tip` and `.k-chart-table`, and in the picture `.k-chart-line`, `.k-chart-dot`, `.k-chart-cross` and `.k-chart-grid`.

On a page with a bar, give a series the same `at` as its part. With [`standOut`](#barjs), the other lines fade when people choose or point at that part. A chart without the part stays as it is.

To show what makes up a whole, use a [bar](styles.md#bars-and-hints).

## Times

Show every time in the person's own zone, with `time.js`:

```js
import { format, formatDate, formatter } from "/_kigumi/ui/time.js";

format(run.startedAt);                    // "Jan 19, 2027, 9:00 AM GMT+1": date, time and zone
formatDate(token.expiresAt);              // "Jan 19, 2027"
const dtf = formatter({ dateStyle: "medium", timeStyle: "short" });
dtf.format(new Date(run.finishedAt));     // your own options, in the person's zone
```

That is the zone they chose in Settings, or else the browser's. Never use `toLocaleString()` or your own `Intl.DateTimeFormat`: the page would mix zones, and a test fails on it.

| You want to | Use |
|---|---|
| Know the zone | `timeZone`. `chosen` is the person's choice, `""` for automatic. `browser` is the browser's. |
| Write its short name, such as `JST` | `zoneName()` |
| Show a time in another zone, such as a schedule's | `formatterIn(zone, opts)`. It gives `null` for an unknown zone. |
| Fill an `<input type="datetime-local">` | `toInput(date)` |
| Read one back | `fromInput(value)`. Send it as UTC, and name the zone in the field's label. |
| Count in calendar days | `wall(date)` and `unwall(w)`. Summer time then does no harm. |

A sandboxed extension has no choice of its own. Use `formatterIn(kigumi.timeZone, opts)` there.

When a person changes their zone, the shell reloads the page.

## Show code

Highlight JSON and YAML in kigumi's colours:

```js
import { highlight } from "/_kigumi/ui/highlight.js";

code.replaceChildren(highlight(JSON.stringify(value, null, 2), "json"));
```

On a page made on the server, mark the code and the shell does it: `<code data-k-highlight="json">`. For code you add later, call `highlightAll(root)`.

- Any content is safe: it is set as text, never as markup.
- Another language, or more than 128 KiB, stays plain.
- Copying gives the plain text.

## Badges on links

Show a [badge.v1](../../../kigumi/docs/plugins/badges.md) badge, such as a count, on links of your page. Give each link `data-badge="<plugin>/<id>"`, then:

```js
const { Badges } = await import("/_kigumi/ui/badges.js");
new Badges(document.querySelector("kigumi-shell")?.events).show(tabs, "component:default/api", true); // badges about this entity
```

`tabs` is the element that holds the links. They stay up to date with live events. `element(badge)` draws one badge yourself, and `view(badge)` tells you what it would show.

The shell already does this for [the sidebar and the top bar](shell.md#badges).

## Sign-in pages

Use `<kigumi-shell bare>`. It loads no navigation. Inside it:

- **`class="k-signin"`** spaces the content.
- **`data-k-title`** on an element fills in kigumi's title.
- **`<a data-k-logins hidden>`** shows by itself, linking to [the chooser](login-chooser.md), when there is more than one way to sign in.

On any page, `<a data-k-settings hidden>` becomes a link to the person's Settings. It shows only for signed-in people.

## Events

The events kigumi's pages fire for your code. They are `CustomEvent`s, with their data in `detail`.

| Event | Fired on | When | `detail` | Bubbles |
|---|---|---|---|---|
| `kigumi:pick` | `<kigumi-picker>` | The user picks a value, after `input` and `change`. | `{value, label, description?}` | yes |
| `kigumi:remove` | `<kigumi-picker>` | A chosen value is removed, after `input` and `change`. | `{value}` | yes |
| `kigumi:inbox-changed` | `document` | Someone changed the inbox. Reload, unless `source` is you. | `{source}`, such as `"shell"` or `"notifications"` | no |
| `kigumi:theme` | An entity tab's or card's element | The page's theme changed. | `{theme}`, `light` or `dark` | no |
| `kigumi:viewport` | An entity tab's or card's element | Another part of the element is in view. | `{viewport: {top, height}}` | no |

- If your page changes the inbox, fire `kigumi:inbox-changed` with your own `source`. The bell then reloads.
- [`catalog-entity-ui.v1`](../../../kigumi/spec/capabilities/catalog-entity-ui.v1/openapi.yml) explains the last two.
- `kigumi:ready` and `kigumi:init` are messages inside the catalog's sandbox. Plugins never use them.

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
| ![rss](icons/rss.svg) | `rss` | ![clock](icons/clock.svg) | `clock` | ![upload](icons/upload.svg) | `upload` |
| ![user-check](icons/user-check.svg) | `user-check` | | | | |

Pages may also use these, which are not nav icons, as `<svg><use href="/_kigumi/ui/icons.svg#i-more"/></svg>`:

| Icon | Name | For |
|---|---|---|
| ![more](icons/more.svg) | `more` | More actions, a menu |
| ![edit](icons/edit.svg) | `edit` | Edit |
| ![copy](icons/copy.svg) | `copy` | Copy to the clipboard |
| ![download](icons/download.svg) | `download` | Download |
| ![external](icons/external.svg) | `external` | Opens outside, in a new tab |
| ![folder](icons/folder.svg) | `folder` | A folder |
| ![x](icons/x.svg) | `x` | Close, deny or remove |
| ![alert](icons/alert.svg) | `alert` | A warning |
| ![star](icons/star.svg) | `star` | Star, or starred |
| ![braces](icons/braces.svg) | `braces` | Code or data, such as JSON |
| ![terminal](icons/terminal.svg) | `terminal` | A command line or command-line tool |
| ![monitor](icons/monitor.svg) | `monitor` | A computer or device |
| ![globe](icons/globe.svg) | `globe` | An address on the network, or the web |

The icons are [Lucide](https://lucide.dev)'s, under the ISC licence, in `web/LICENSE-icons`.
<!-- /icons -->
