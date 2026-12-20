# ui-shell

The look and feel of [kigumi](https://kigumi.sadman.xyz/kigumi): one top bar, sidebar and design system across every plugin, with your brand on it.

## Features

- **Consistent UI** for every plugin page: navigation, user menu, light and dark themes.
- **Version at the foot of the sidebar:** signed-in users see which kigumi they are on, for when they ask for help; guests and anyone not signed in never do, and core's `server.hideVersion` keeps it from users altogether. Admins also see it on the Status page.
- **Your branding:** name, colours, logo and favicon. Text colours and the dark theme are worked out for you, with accessible contrast.
- **Home page** at `/` with every tool the user may open.
- **Sign-in page** that lists every way to sign in.
- **Settings:** each person's own pages in one place, from the user menu: General (account, theme and time zone, which follow them to every browser), each plugin's account pages such as Notifications and API tokens, and Signed-in devices.
- **Signed-in devices:** users see where they are signed in and sign out any device; admins with `core.sessions.manage` do the same for anyone.
- **Live events:** one stream of core's event hub per browser, held by one tab and shared with the others, so the bell (and any page, through `shell.events`) hears at once when something changed; polling stays as the safety net. Admins with `core.events.watch` get an **Events** page (user menu, admin): live events with their data, who watches and how far behind, and the event types plugins publish. Users with `core.status.read`, admins by default and anyone it is granted to, get a **Status** page (user menu, help): every plugin's status and since when, the conditions it reports, its restarts (and those after it stopped answering) and its circuit breaker, refreshed every 5 seconds; those with `core.plugins.restart` too may restart a plugin core runs.
- **Browser telemetry:** with core's [`telemetry.browser`](../../kigumi/docs/operations.md#browser-telemetry) on, every page, each plugin's too, sends its web vitals, page load and script errors, and for a sampled share of page loads its spans, to core, which counts them and passes on what may leave the browser. A sampled page's calls carry `traceparent`, so one trace runs from the click through core to the plugin. The shell loads `telemetry.js` only when `/_kigumi/me` says to, never for a browser that sends Global Privacy Control, and a failure there never breaks the page. Nothing is loaded from elsewhere.
- **Badges:** a count or a word beside a sidebar entry, such as what waits for the user, from any plugin that serves [badge.v1](../../kigumi/docs/plugin-development.md#badges); kigumi.yml chooses which (`plugins[].nav.badge`). Pages get the same with `badges.js`, such as the catalog's entity tabs. A slow or failing provider never holds up the page.
- **Fast navigation:** cached chrome, smooth page transitions and prefetch on hover.
- **Design kit** (`kit.css`) for plugin authors: plain HTML looks right with no classes.
- Self-contained: fonts and icons are bundled.

Optional. Without it every plugin still works, unstyled.

## Quick start

```yaml
plugins:
  - name: ui-shell
    run: ./kigumi-plugins/ui-shell/bin/ui-shell
    config:
      title: Acme Platform
      colors:
        primary: "#0b6e4f"
        header: "#0b3d2e"
      logo: /etc/kigumi/acme-logo.svg
```

## Configuration

| Key | Default | Description |
|---|---|---|
| `title` | `kigumi` | Name in the top bar |
| `colors` | `primary: "#2457c5"` | `primary`, `secondary` and `header` brand colours |
| `logo` | none | SVG, PNG or WebP file for the top bar and sign-in page |
| `logoDark` | `logo` | Logo for the dark theme |
| `favicon` | `logo` | Browser tab icon |
| `styles` | none | Fine-tune design tokens: `base` for both themes, `light` and `dark` for one |
| `css` | none | Extra stylesheet, such as your own font |
| `header` | all | Plugins' top bar items to show, as `plugin/id`, in this order; `[]` shows none |

Branding files are read when kigumi starts. Everything here is public, since the sign-in page uses it.

With plugin access checks on, users need `plugin.access` on `ui-shell` to see the home page.

## Learn more

- [Branding](docs/branding.md): colours, logo, design tokens and custom CSS
- [Building plugin pages](docs/plugin-pages.md): using the shell and `kit.css` in a plugin
- [Login chooser](docs/login-chooser.md): how the sign-in page works

## Development

```sh
make build
make test
make telemetry   # rebuild web/telemetry.js after changing telemetry/src or a version
```

`web/telemetry.js` is built from [`telemetry/src/telemetry.js`](telemetry/src/telemetry.js) with OpenTelemetry for JavaScript and web-vitals, at the exact versions [`telemetry/package-lock.json`](telemetry/package-lock.json) pins, by [`telemetry/build.mjs`](telemetry/build.mjs). The bundle is committed, so building the plugin needs no Node.js; its header lists each package's version and the hash of what it was built from, and a test fails when it is stale or a package is not Apache-2.0 ([`web/LICENSE-telemetry`](web/LICENSE-telemetry)).

Icons from [Lucide](https://lucide.dev) (ISC). Inter and JetBrains Mono under the SIL Open Font License. OpenTelemetry for JavaScript and web-vitals under the Apache License 2.0.
