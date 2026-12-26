# auth-guest

Guest access for [kigumi](https://kigumi.sadman.xyz/kigumi). Let people browse without an account, while your policies decide what they can see.

All guests share one identity, in the group `group:default/guest`. The plugin stores nothing about the person.

## Quick start

Install it next to a real sign-in, and list it **last**. kigumi asks sign-in plugins in this order, so a real sign-in then wins over a guest session:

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

Then allow guests what they should see. With [permission-rbac](../permission-rbac/README.md), bind roles to `group:default/guest`. Guests get only what your policies allow.

## Modes

| Mode | Who is a guest |
|---|---|
| `optional` (default) | People who click "Continue as guest". Everyone else signs in. |
| `auto` | Everyone not signed in. Nobody is asked to sign in, but they can. |

In both modes, API calls with wrong credentials are refused, never treated as guests.

## Configuration

| Key | Default | Description |
|---|---|---|
| `mode` | `optional` | `optional` or `auto`. See [Modes](#modes). |
| `label` | `Continue as guest` | Button text on the sign-in page. |
| `icon` | `user` | Button [icon](../ui-shell/docs/plugin-pages.md#icons). |
| `sessionTTL` | `12h` | How long a guest session lasts. |
| `secureCookie` | `false` | Set `true` behind HTTPS. |

To end every guest session, run this where your `kigumi.yml` is. It works while kigumi runs:

```sh
kigumi plugins exec auth-guest sign-out
```

The plugin keeps one thing, the key that guest sessions are signed with. It is in `store.db` in the data directory, or in [PostgreSQL](../../kigumi/docs/configuration/database.md).

## Development

```sh
make build
make test
```
