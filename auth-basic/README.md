# auth-basic

Username and password sign-in for [kigumi](https://kigumi.sadman.xyz/kigumi). Good for small teams, homelabs and service accounts. For an organisation with an identity provider, use [auth-oidc](../auth-oidc/README.md), alone or next to this one.

## Features

- **Users managed from the command line,** applied within a second, no restart.
- **Browser sign-in** with a session cookie, and **HTTP Basic** for scripts and CLIs.
- **Brute-force protection:** a user name is locked for a minute after 5 failed attempts.
- **Instant revocation:** changing a password or removing a user ends their sessions.
- Passwords hashed with bcrypt.

## Quick start

```yaml
plugins:
  - name: auth-basic
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
    config:
      secureCookie: true
```

Create a user, using the plugin's data directory under kigumi's `dataDir`:

```sh
auth-basic users add alice --groups admins --data-dir data/auth-basic
```

Users sign in at `/auth/login`. Scripts can send credentials directly:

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
| `secureCookie` | `false` | Set `true` behind HTTPS |
| `sessionTTL` | `12h` | How long a sign-in lasts |
| `label` | `Username and password` | Button text on the sign-in page |
| `icon` | `lock` | Button [icon](../ui-shell/docs/plugin-pages.md#icons) |

## Security

- Protect the data directory. `session.key` signs sessions, and `users.json` holds password hashes.
- Delete `session.key` to sign everyone out.
- Use the CLI, not a text editor, to change users. It writes safely while kigumi runs.
- Lockouts are kept in memory and reset when the plugin restarts.

## Example

[`examples/`](examples) is the smallest setup: sign-in only. Run `examples/seed-users.sh` after `make build` to create `alice` and `bob`, then `kigumi run -c examples/kigumi.yml`.

## Development

```sh
make build
make test
```
