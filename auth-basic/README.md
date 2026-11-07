# auth-basic

Username and password login for [kigumi](https://kigumi.sadman.xyz/kigumi). It provides the `auth.v1` capability: core asks it "who is this request?" for every proxied request, and it answers from a signed session cookie (browsers) or HTTP Basic credentials (API and CLI clients).

Pages use the kigumi shell when `ui-shell` is installed.

Use it for small teams and homelabs. For an organisation with an identity provider, use `auth-oidc` instead, or next to it: core asks every installed `auth.v1` provider in turn, so password users, SSO users and guests (`auth-guest`) can share one deployment, and with two or more logins the shell's sign-in page (`ui-shell`, `/home/login`) lets the user pick one.

## Where user data lives

Users are kept in the plugin's data directory, never in `kigumi.yml`. In managed mode core creates the directory (mode `0700`) and passes it as `KIGUMI_DATA_DIR`. With `auth.users: catalog` in `kigumi.yml`, profile and group membership come from catalog `User` and `Group` entities instead (see the catalog plugin); credentials always stay here.

| File | Purpose |
|---|---|
| `users.json` | Users with bcrypt (cost 12) password hashes, groups and creation time. Mode `0600`. |
| `users.lock` | Lock file taken by the CLI while it writes. |
| `session.key` | 32 random bytes used to sign session cookies. Mode `0600`, created on first start. |

Do not edit `users.json` by hand: use the CLI, which locks, writes a temp file, syncs and renames atomically. The server only reads the file and picks up changes within about a second, so you do not need to restart it.

## Managing users

```sh
auth-basic users add alice --groups dev,ops --data-dir <kigumi dataDir>/auth-basic
auth-basic users passwd alice --data-dir <kigumi dataDir>/auth-basic
auth-basic users groups alice dev          # replaces groups; "" clears them
auth-basic users remove alice
auth-basic users list                      # username, groups, created; never hashes
```

- `--data-dir` works on every `users` command and defaults to `$KIGUMI_DATA_DIR`.
- `add` and `passwd` prompt for the password twice without echo. When stdin is not a terminal they read two lines from it, so `printf 'secret123\nsecret123\n' | auth-basic users add alice` works in scripts.
- Passwords need at least 8 characters.
- Usernames are stored lowercase and match `^[a-z0-9._@-]{1,64}$`. Groups match `^[a-z0-9._-]{1,64}$`.
- Errors print a message and exit with status 1.
- Removing a user, changing groups or changing a password takes effect within a second, including for sessions already issued: a password change or removal ends that user's existing sessions.

## Configuration

Set in `kigumi.yml` under the plugin's `config`. There is nothing about users here.

| Key | Type | Default | Meaning |
|---|---|---|---|
| `sessionTTL` | string (Go duration) | `12h` | How long a login stays valid. |
| `secureCookie` | boolean | `false` | Mark the cookie `Secure`. Set `true` behind HTTPS. |
| `label` | string, 1 to 64 characters | `Username and password` | Text of this login's button on the sign-in chooser. |
| `icon` | one of the shell's icon names (`key`, `lock`, `shield`, `user`, `cloud`, ...) | `lock` | Icon of this login on the sign-in chooser (manifest `auth.icon`). |

```yaml
apiVersion: kigumi/v1

plugins:
  - name: auth-basic
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
    config:
      sessionTTL: 12h
      secureCookie: true
```

## Login, logout and API clients

- Login: `<mount>/login?next=<path>` (default `/auth/login`; the mount is whatever kigumi mounts the plugin at). After a successful login the browser is redirected to `next`, which must be a local path (anything else, such as `//host` or `https://host`, becomes `/`).
- Logout: `POST <mount>/logout` clears the cookie in the browser and redirects to `/`. Sessions are stateless, so a copied cookie stays valid until it expires or the user's password changes.
- A session also ends when `sessionTTL` is lowered below its age, or when the user is removed.
- The session cookie is `kigumi_session` with `Path=/`, `HttpOnly` and `SameSite=Lax`. The manifest declares it (`auth.cookies`), so core asks this plugin about requests that carry it and strips it from requests to every other plugin. Core also asks this plugin about any request with an `Authorization` header (HTTP Basic below); it is not asked about anonymous requests (`auth.anonymous: false`).
- The manifest's `auth.label` is the configured `label`. In managed mode core passes the config as `KIGUMI_CONFIG` before it reads the manifest, so the label applies at once. Core reads an external plugin's manifest before it pushes the config, so there the default label is shown.
- API and CLI clients can send HTTP Basic credentials instead: `curl -u alice:secret https://host/api/...`. Core forwards the `Authorization` header to this plugin to resolve them.

After 5 failed logins for a username within 15 minutes, that username is locked for 1 minute: form and Basic attempts fail, and the form shows the same "invalid username or password" error. A successful login resets the count. The counters are in memory and reset when the plugin restarts.

## Running outside core

In managed mode core sets everything through `KIGUMI_*` environment variables. For an external service: `KIGUMI_TOKEN` is required, and the listen address comes from `KIGUMI_LISTEN` (`unix:<path>`) or `-listen` (default `127.0.0.1:9100`). Every request, including user traffic under `/auth`, must carry `Authorization: Bearer <KIGUMI_TOKEN>`; others get `401`. Pass the data directory with `KIGUMI_DATA_DIR` or `--data-dir`. Run `auth-basic -h` for usage.

## Security notes

- Set `secureCookie: true` when kigumi is served over HTTPS.
- Protect the data directory: whoever can read `session.key` can forge sessions, and `users.json` holds password hashes.
- Deleting `session.key` logs everyone out (a new key is generated on the next start).
- The failed-login limiter is in memory only.
- Passwords are hashed with bcrypt at cost 12; unknown usernames are checked against a dummy hash so response time does not reveal which users exist.

## Example

`examples/kigumi.yml` is the smallest setup: login only, users and groups kept
by auth-basic. After `make build`, `examples/seed-users.sh` creates `alice`
(group `admins`) and `bob` (group `dev`) in `examples/data/auth-basic`; then
run `kigumi run -c examples/kigumi.yml` and open
http://127.0.0.1:8080/auth/login. For groups from a catalog, see
`../examples/demo`.

## Build and test

```sh
make build   # writes bin/auth-basic
make test    # go vet and go test
```
