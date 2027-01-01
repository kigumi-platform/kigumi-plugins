# What the shell does

The shell draws everything around a plugin's page, and does this by itself. Read it to know what people see, or why something shows as it does. To write a page, start with [Build plugin pages](plugin-pages.md).

## Sidebar

The sidebar lists what the user can open, from core's `/_kigumi/nav`.

- **On a wide screen,** a button shrinks it to icons. The browser remembers that (`kigumi.nav`).
- **Below 768 px,** it opens over the page.

When nobody is signed in and there is a way to, the shell sends them to sign in and back.

## Theme

The theme button switches between light and dark. Until the person uses it, the page follows the system. "Match system theme" in the user menu goes back to that.

The choice follows the person to all their browsers, when core keeps their preferences. The first time, core takes over what the browser had. A sign-in page saves nothing.

## User menu

- **Signed in:** Your profile, Settings, links that plugins add for administration and help, and Sign out.
- **Guests:** the help links. A Sign in link beside the menu brings them back to the page.

Help is about kigumi itself, so that the sidebar is about your services:

- **User guide:** how to use kigumi. Set the [`guide`](../README.md#configuration) to have your own.
- **API reference:** kigumi's APIs, with the [api-docs](../../api-docs/README.md) plugin.
- **Status:** whether every plugin works, for those with `core.status.read`.

## Settings

A person's own pages, in one place:

- **General:** who they are, their theme and their time zone.
- **Pages of plugins,** such as Notifications and API tokens.
- **Signed-in devices,** when core keeps sessions.

**To add yours,** add a [`ui.menu`](../../../kigumi/docs/plugins/manifest.md) link in the `account` section, which is the default. Nothing else is needed. Settings then shows beside every page at or below that path.

An administrator's page below such a path doesn't belong there. Mark it with `<kigumi-shell admin>`. When an administration or help link of the menu is a closer match, that is not needed: `/tokens/all` is not part of API tokens.

Guests and service accounts have no Settings. With an older core, these links are in the user menu itself.

## Top bar

Plugins add items to the top bar with `ui.header` in their manifest. Signed-in users see those they can open. The operator chooses which, and their order, with [`header`](../README.md#configuration).

An item is a link, unless its `panel` names something the shell can draw. Today that is `inbox.v1`, the bell.

### The bell

The bell opens the latest notifications. People can open them, mark them read or dismiss them. When the plugin answers `404` or `403`, the bell is a plain link.

**Pop-ups.** New notifications also pop up in a corner. People choose which: urgent ones (the default), all or none.

- Each shows once, in one tab, if it came in the last 10 minutes and is unread. Several become one.
- Opening one marks it read. It stays while someone points at it.

**Desktop notifications.** When people turn them on in a browser, the same notifications show there instead, while kigumi is open but not in view. A window behind another app is not in view. With every kigumi tab closed, nothing shows: kigumi doesn't use Web Push.

## Badges

An item of the sidebar or the top bar can show a [badge](../../../kigumi/docs/plugins/badges.md), such as what waits for the user. Its plugin names one, or kigumi.yml does (`plugins[].nav.badge`).

- It shows a count, up to 99+, or a short word. In the narrow sidebar it is a dot.
- **Slow plugins don't hold up the page.** A badge that takes over a second, or fails, isn't shown.
- **It is asked again** a second after an event about the user, and every 5 minutes. Without live events, that is every minute.

The bell shows its plugin's badge. Without one, it shows the number of unread notifications.

## Loading pages

Every link loads a whole page. The shell makes that look smooth:

- **It draws at once.** The top bar and sidebar come from the last answers, kept in the tab's `sessionStorage`, and change only when the new answers differ. They are cleared on sign-out, on a sign-in page, and when the user changes.
- **Nothing jumps.** `kit.css` keeps the space for the top bar and sidebar until they are there.
- **Pages fade** into each other for 150 ms, except for people who prefer less motion.
- **Links load ahead** when people point at them. So a `GET` must never change anything. Left out are `/_kigumi`, `/api`, the sign-in pages and sign-out.

When core can't answer, a banner says so, and the page itself still works.

## Browser telemetry

With core's [`telemetry.browser`](../../../kigumi/docs/operations/telemetry.md#browser-telemetry) on, every page reports how fast it loaded and which errors its scripts threw. Your page needs nothing for it.

On some page loads, it also traces calls made with `fetch` to kigumi. A plugin built with the SDK then continues the trace. `XMLHttpRequest` isn't traced.

**Never put a secret or personal data in a page's path or in an error you throw.** Core removes the query and fragment of a URL, but keeps its path and the error's text.

Nothing loads in a browser that sends Global Privacy Control, and a failure never breaks the page.

## Files

The shell's files are at `/_kigumi/ui/<file>`:

`kit.css`, `shell.js`, `picker.js`, `pager.js`, `chart.js`, `bar.js`, `redraw.js`, `time.js`, `highlight.js`, `popups.js`, `badges.js`, `tabs.js`, `telemetry.js`, `dev.js`, `icons.svg`, `inter.woff2`, `jetbrains-mono.woff2` and `logo`. When they are set, also `logo-dark` and `favicon`.

Browsers keep the fonts for a week. They check the others each time, with an `ETag`.
