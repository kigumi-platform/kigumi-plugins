# auth-guest

Guest access for [kigumi](https://kigumi.sadman.xyz/kigumi). Let people browse without an account, while your policies decide what guests can see.

## Features

- **Two modes:** a "Continue as guest" button, or guest access for everyone not signed in.
- **Safe by default:** guests get one shared identity, `group:default/guest`, and only what your policies allow.
- **Real sign-in always wins** over a guest session.
- Stores nothing about the person.

## Quick start

Install it next to a real sign-in, and list it **last**:

```yaml
plugins:
  - name: auth-basic
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
    trustRoot: true
  - name: auth-guest
    run: ./kigumi-plugins/auth-guest/bin/auth-guest
    trustRoot: true
    config:
      mode: optional
```

Then allow guests what they should see. With [permission-rbac](../permission-rbac/README.md), bind roles to `group:default/guest`.

## Modes

| Mode | Who is a guest |
|---|---|
| `optional` (default) | People who click "Continue as guest". Everyone else signs in |
| `auto` | Everyone not signed in. Nobody is asked to sign in, but they can |

API calls with wrong credentials are refused in both modes, never treated as guests.

## Configuration

| Key | Default | Description |
|---|---|---|
| `mode` | `optional` | `optional` or `auto` |
| `label` | `Continue as guest` | Button text on the sign-in page |
| `icon` | `user` | Button [icon](../ui-shell/docs/plugin-pages.md#icons) |
| `sessionTTL` | `12h` | How long a guest session lasts |
| `secureCookie` | `false` | Set `true` behind HTTPS |

Delete `guest.key` in the plugin's data directory to end every guest session.

## Development

```sh
make build
make test
```
