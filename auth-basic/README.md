# auth-basic

Username and password sign-in for [kigumi](https://kigumi.sadman.xyz/kigumi). Good for small teams, homelabs and service accounts. For an organisation with an identity provider, use [auth-oidc](../auth-oidc/README.md), alone or next to this one.

## Features

- **Users managed from the command line,** applied within a second, no restart.
- **Browser sign-in,** with the session kept by kigumi itself (its `auth.sessions` settings), and **HTTP Basic** for scripts and CLIs.
- **Brute-force protection:** a user name is locked for a minute after 5 failed attempts.
- **Quick revocation:** changing a password or removing a user ends their sessions within 15 seconds, and group changes apply as quickly.
- **API tokens follow the users file:** kigumi asks this plugin who a token's owner is now (auth.v1 `user`) at most hourly, so group changes and removed users reach their API tokens within the hour.
- Passwords hashed with bcrypt.

## Quick start

```yaml
plugins:
  - name: auth-basic
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
    trustRoot: true
```

Create a user, using the plugin's data directory under kigumi's `dataDir`:

```sh
auth-basic users add alice --groups admins --data-dir data/auth-basic
```

Users sign in from kigumi's sign-in page and sign out from its menu. Scripts can send credentials directly:

```sh
curl -u alice:secret https://kigumi.example.com/api/...
```

## Managing users

```sh
auth-basic users add alice --groups dev,ops
auth-basic users passwd alice
auth-basic users groups alice dev          # replaces groups; "" clears them
auth-basic users remove alice
auth-basic users list
```

- Passwords are asked twice without echo. In scripts, pipe them: `printf 'pw\npw\n' | auth-basic users add alice`.
- Passwords need at least 8 characters. User names are lowercase.
- `--data-dir` defaults to `$KIGUMI_DATA_DIR`.

With `auth.users: catalog` in `kigumi.yml`, groups and profile come from catalog `User` entities instead. Passwords always stay with this plugin.

## Configuration

| Key | Default | Description |
|---|---|---|
| `sessionTTL` | `12h` | How long a sign-in lasts at most. kigumi's `auth.sessions` (idle timeout, maximum age) applies as well |
| `label` | `Username and password` | Button text on the sign-in page |
| `icon` | `lock` | Button [icon](../ui-shell/docs/plugin-pages.md#icons) |
| `addressFailures` | `20` | Failed sign-ins from one address, of any users, within 15 minutes that lock the address out for 15 minutes. `0` turns it off |

## Security

- Protect the data directory. `users.json` holds password hashes, and `session.key` ties each session to the password it signed in with.
- Delete `session.key` and restart the plugin to sign everyone out within 15 seconds.
- Use the CLI, not a text editor, to change users. It writes safely while kigumi runs.
- Failed sign-ins are limited by user and by address, on the sign-in page and over HTTP Basic alike. Five failures for one user within 15 minutes lock that user for a minute, which stops guessing one user's password. `addressFailures` failures from one address, of any users, lock the address for 15 minutes, which stops password spraying: a few common passwords tried across many users, under each user's limit. IPv6 addresses count by their /64. A locked sign-in fails as a wrong password does. A success clears the user's failures, never the address's.
- The address is the one kigumi gives the plugin. Behind a proxy, list it in kigumi's `server.trustedProxies`, or every caller has the proxy's address and one sprayer locks everyone out. Many users behind one NAT share an address: raise `addressFailures` for them.
- Lockouts are kept in memory and reset when the plugin restarts.
- When kigumi asks a user to confirm it's them, such as before making an API token, the plugin shows its form as **Confirm it's you** and asks for the password again.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="auth-basic"`; sessions started are core's `kigumi_auth_signins_total`. It serves [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `auth_basic_password_checks_total` | counter | `result` (`success`, `wrong_password`, `unknown_user`, `locked`) | Passwords checked, on the sign-in page and over HTTP Basic. `locked` is refused unchecked, the user or address being locked out. A rise in `unknown_user` is someone guessing names; in `wrong_password` across many users, password spraying |
| `auth_basic_lockouts_total` | counter | `by` (`user`, `address`) | Lockouts after too many failed sign-ins |

## Development

```sh
make build
make test
```
