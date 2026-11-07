# auth-guest

Guest access for [kigumi](https://kigumi.sadman.xyz/kigumi). It provides `auth.v1`, but it never names a user: when it vouches for a request it answers `{"guest": true}`, and core signs the one canonical guest identity (`user:default/guest` in `group:default/guest`, with the `guest` claim). Plugins see that claim and decide what guests may do, so installing this plugin never opens everything; with permission-rbac, bind roles to `group:default/guest`.

Install it next to a real login (`auth-basic`, `auth-oidc`) and list it **last** in `kigumi.yml`: core asks the providers whose cookies a request carries in `kigumi.yml` order, so a signed-in user's session is found before a leftover guest cookie.

## Modes

| `mode` | Who is a guest | Chooser button ("Continue as guest") |
|---|---|---|
| `optional` (default) | Only browsers that chose it: the button sets a guest cookie. Everyone else is sent to sign in. | Sets the cookie and goes on to `next`. |
| `auto` | Every request that no other provider recognised and that carries no `Authorization` header. Nobody is ever sent to sign in; "Sign in" in the top bar leads to the chooser. | Just goes on to `next`, so a guest who opened the chooser can go back. |

In both modes a valid guest cookie makes the request a guest.

Core asks this plugin about requests no other provider recognised (the manifest says `auth.anonymous: true`), and about requests carrying its cookie. A request with an `Authorization` header that no other provider accepted is answered `{"identity": null}` even in mode `auto`, so an API client with wrong credentials gets core's `401` rather than quietly seeing what guests see.

## Configuration

| Key | Type | Default | Meaning |
|---|---|---|---|
| `mode` | `optional` or `auto` | `optional` | See above. |
| `label` | string, 1 to 64 characters | `Continue as guest` | Text of the button on the sign-in chooser (manifest `auth.label`). |
| `icon` | one of the shell's icon names (`key`, `lock`, `shield`, `user`, `cloud`, ...) | `user` | Icon of this login on the sign-in chooser (manifest `auth.icon`). |
| `sessionTTL` | string (Go duration, at least `1s`) | `12h` | How long a guest cookie lasts. Lowering it ends cookies already issued. |
| `secureCookie` | boolean | `false` | Mark the cookie `Secure`. Set `true` behind HTTPS. |

```yaml
plugins:
  - name: auth-basic
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
  - name: auth-guest                     # last: real sessions are found first
    run: ./kigumi-plugins/auth-guest/bin/auth-guest
    config:
      mode: optional
```

The label is read from the manifest. In managed mode core passes the config as `KIGUMI_CONFIG` before it reads the manifest, so a configured label applies at once; for an external plugin core reads the manifest before pushing the config, so the default label is shown.

## Endpoints

Under the mount (default `/guest`; the plugin follows `X-Forwarded-Prefix`):

- `GET <mount>/login?next=<path>` (the manifest's `ui.entry`): in mode `optional` sets the guest cookie, then `303` to `next`. `next` must be a local path; anything else (`//host`, `https://host`, control characters) becomes `/`. It is a `GET` so the chooser can link to it: the only state it creates is a guest session, and that never outranks a real one.
- `POST <mount>/logout` (`ui.logout`): clears the cookie and redirects to `/`. With a real login installed and mode `optional`, core then sends the browser to sign in again.

The cookie is `kigumi_guest` with `Path=/`, `HttpOnly` and `SameSite=Lax`. It holds only an HMAC-signed issue and expiry time, nothing about the person. The manifest declares it (`auth.cookies`), so core strips it from requests to other plugins.

## Data

With a data directory (`KIGUMI_DATA_DIR`, or `--data-dir`), the HMAC key is kept in `guest.key` (32 random bytes, mode `0600`, created on first start), so guest cookies survive restarts; delete it to end every guest session. Without one the key is random per process. Nothing else is stored.

## Running outside core

`KIGUMI_TOKEN` is required; the listen address comes from `KIGUMI_LISTEN` (`unix:<path>`) or `-listen` (default `127.0.0.1:9104`). Every request must carry `Authorization: Bearer <KIGUMI_TOKEN>`. Run `auth-guest -h` for usage.

## Build and test

```sh
make build   # writes bin/auth-guest
make test    # go vet and go test -race
```
