# ui-shell

The look and feel of [kigumi](https://kigumi.sadman.xyz/kigumi): one top bar, sidebar and design system across every plugin, with your brand on it.

## Features

- **One look for every plugin:** a sidebar, a user menu, and light and dark themes.
- **Your branding:** name, colours, logo and favicon. The dark theme and readable text colours are worked out for you.
- **A home page** at `/`, with every tool the user can open.
- **A sign-in page** that lists every way to sign in.
- **Settings:** each person's account, theme, time zone, notifications and API tokens in one place.
- **Signed-in devices:** people see where they are signed in, and can sign out any device.
- **Notifications** in the bell, as pop-ups, and on the desktop.
- **Live pages:** the bell and [badges](docs/shell.md#badges) change at once when something happens.
- **Fast navigation:** pages draw at once, fade into each other, and load ahead when you point at a link.
- **A design kit** for plugin authors: plain HTML looks right without classes.

Fonts and icons are included, so nothing loads from other sites. The plugin is optional: without it, every plugin works, unstyled.

[What the shell does](docs/shell.md) has the details.

## Pages for administrators

| Page | Who can open it | What it shows |
|---|---|---|
| **Status** (user menu, help) | `core.status.read`: administrators by default | Each plugin's status, conditions, restarts and circuit breaker, every 5 seconds. **Needs attention** marks a plugin that works but reports a problem. Click a count to see only those. `core.plugins.restart` adds a Restart button. |
| **Events** (user menu, admin) | `core.events.watch` | Live events with their data, who is listening and how far behind, and the types plugins publish. |
| **User sessions** (user menu, admin) | `core.sessions.manage` | Where a person is signed in, with a way to sign them out of one device or all. |

Signed-in users see kigumi's version at the foot of the sidebar, for when they ask for help. Guests never do. `server.hideVersion` in kigumi.yml hides it from users. Administrators still see it on the Status page.

With core's [`telemetry.browser`](../../kigumi/docs/operations/telemetry.md#browser-telemetry) on, pages [report their speed and errors](docs/shell.md#browser-telemetry).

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
| `logo` | kigumi's | SVG, PNG or WebP file for the top bar and sign-in page |
| `logoDark` | `logo` | Logo for the dark theme |
| `favicon` | `logo` | Browser tab icon |
| `styles` | none | Fine-tune design tokens: `base` for both themes, `light` and `dark` for one |
| `css` | none | Extra stylesheet, such as your own font |
| `guide` | [Using kigumi](https://kigumi.sadman.xyz/docs/using-kigumi/) | Where **User guide** in the user menu goes: a URL, or a path such as `/docs/`. Set your own guide here, or `""` for no link |
| `header` | all | Plugins' top bar items to show, as `plugin/id`, in this order; `[]` shows none |

Branding files are read when the config is applied, so restart the plugin after changing one. **Everything here is public,** because the sign-in page uses it.

With plugin access checks on, users need `plugin.access` on `ui-shell` to see the home page.

## Learn more

- [Branding](docs/branding.md): colours, logo, design tokens and custom CSS
- [Build plugin pages](docs/plugin-pages.md): use the shell in your plugin
- [Styles](docs/styles.md): the classes of `kit.css`
- [What the shell does](docs/shell.md): navigation, settings, notifications and badges
- [Sign-in chooser](docs/login-chooser.md): the page that lists the ways to sign in

## Development

```sh
make build
make test
make telemetry   # rebuild web/telemetry.js after changing telemetry/src or a version
```

`web/telemetry.js` is built from [`telemetry/src/telemetry.js`](telemetry/src/telemetry.js) by [`telemetry/build.mjs`](telemetry/build.mjs). It uses OpenTelemetry for JavaScript and web-vitals, at the versions in [`telemetry/package-lock.json`](telemetry/package-lock.json).

The built file is committed, so you need no Node.js to build the plugin. Its header lists the versions and a hash of its sources. A test fails when it is out of date, or when a package isn't under [Apache-2.0](web/LICENSE-telemetry).

Icons from [Lucide](https://lucide.dev) (ISC). Inter and JetBrains Mono under the SIL Open Font License. OpenTelemetry for JavaScript and web-vitals under the Apache License 2.0.
