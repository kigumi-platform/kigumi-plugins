# auth-oidc

Single sign-on for [kigumi](https://kigumi.sadman.xyz/kigumi) with any OpenID Connect provider (Keycloak, Authentik, Microsoft Entra ID, Google, Dex, ...). It provides `auth.v1`: users sign in at the provider with the authorization code flow, and the plugin keeps a server-side session that answers core's "who is this request?".

Go standard library only, including the JOSE parts (ID token signatures are checked with `crypto/rsa` and `crypto/ecdsa`). Pages use the kigumi shell when `ui-shell` is installed.

## How it works

1. `GET <mount>/login?next=<path>` (the manifest's `ui.entry`, default mount `/oidc`; `GET` only, like `/callback`) reads the provider's discovery document, remembers a fresh `state`, `nonce` and PKCE verifier (S256) for this sign-in, sets the short-lived `kigumi_oidc_flow` cookie that ties them to this browser, and redirects to the provider.
2. The provider sends the browser back to `<mount>/callback`. The plugin checks that `state` belongs to a sign-in started by this same browser (one use only, within 10 minutes), redeems the code at the token endpoint with the PKCE verifier and the client credentials, and verifies the ID token:
   - signature with a key from the provider's JWKS (`RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`, `ES512`; never `none` or HMAC), and an algorithm the provider announces;
   - `iss` equal to the discovered issuer, `aud` containing `clientId` (and `azp` equal to it when present or when there are several audiences);
   - `exp`, `iat` and `nbf` with one minute of clock skew;
   - `nonce` equal to the one sent.
3. The user name is the `usernameClaim` claim (default `preferred_username`), lowercased, which must match `^[a-z0-9._@-]{1,128}$`. It never contains `:` or `/`, so it cannot pose as another entity ref. A missing or unusable claim shows an error page.
4. A session is created and the browser gets the `kigumi_oidc` cookie, then goes on to `next` (a local path; anything else becomes `/`).

Core's authenticate calls are answered from the session alone, with `{"sub": "<user name>", "name": ..., "email": ...}` from the ID token's `name` and `email` claims. Core turns the name into `user:default/<user name>`. Groups do not come from the provider: with `auth.users: catalog` in `kigumi.yml`, core takes them, and the profile, from the matching catalog `User` entity, so add one per person (`metadata.name` = the user name).

Discovery is cached for an hour and the JWKS until an ID token names a key id it does not have (key rotation), with refetches for unknown key ids at most every 10 seconds, and at the latest after an hour. Both are fetched on first use, not at start, so the plugin starts, and existing sessions keep working, while the provider is down.

Errors at the provider (`error=access_denied` when the user cancels, and so on), an expired or foreign `state`, a failed code exchange or a rejected token show a "Sign-in failed" page in the bare kigumi shell, with the same Content-Security-Policy as auth-basic's login page and a "Try again" link. Only fixed messages and well-formed error codes are shown; details go to the log.

## Configuration

| Key | Type | Default | Meaning |
|---|---|---|---|
| `issuer` | URL, required | | The provider's issuer. Discovery is `<issuer>/.well-known/openid-configuration`. Must be `https`, or `http` on a loopback host (`127.0.0.1`, `::1`, `localhost`); the same holds for the endpoints it announces. |
| `clientId` | string, required | | The client registered at the provider. |
| `clientSecretFile` | path | none (public client) | File holding the client secret; one trailing newline is dropped. Read when the config is applied, sent only to the token endpoint (HTTP Basic, or `client_secret_post` when the provider supports only that) and never logged. Without it the client is public and relies on PKCE. |
| `scopes` | list of strings | `[openid, profile, email]` | Must include `openid`. |
| `label` | string, 1 to 64 characters | `Sign in with SSO` | Text of this login's button on the sign-in chooser (manifest `auth.label`). |
| `icon` | one of the shell's icon names (`key`, `lock`, `shield`, `user`, `cloud`, ...) | `key` | Icon of this login on the sign-in chooser (manifest `auth.icon`). |
| `usernameClaim` | string | `preferred_username` | ID token claim used as the kigumi user name. |
| `redirectURL` | URL | `<KIGUMI_BASE_URL><mount>/callback` | The callback URL; register exactly this at the provider. |
| `postLogoutRedirectURL` | URL | `<KIGUMI_BASE_URL>/` | Where the provider sends the browser after logout (when it supports logout). Register it at the provider if it asks. |
| `secureCookie` | boolean | `false` | Mark the cookies `Secure`. Set `true` behind HTTPS. |
| `sessionTTL` | Go duration, at least `1m` | `12h` | How long a session lasts. Lowering it ends older sessions. It does not follow the ID token's expiry. |

Secrets never go in `kigumi.yml`: put the client secret in a file (mode `0600`, readable by the user kigumi runs as) and point `clientSecretFile` at it. `KIGUMI_BASE_URL` is core's `server.baseUrl` (default `http://localhost:<port>`): set `server.baseUrl` to the URL users really open, since the callback must come back to the same host for the cookies to be there. The mount comes from `X-Forwarded-Prefix`.

The label is read from the manifest. In managed mode core passes the config as `KIGUMI_CONFIG` before it reads the manifest, so a configured label applies at once; for an external plugin core reads the manifest before pushing the config, so the default label is shown.

```yaml
apiVersion: kigumi/v1

server:
  baseUrl: https://kigumi.example.com

auth:
  users: catalog                  # groups and profile from catalog User entities

plugins:
  - name: auth-oidc
    run: ./kigumi-plugins/auth-oidc/bin/auth-oidc
    config:
      issuer: https://sso.example.com/realms/acme
      clientId: kigumi
      clientSecretFile: /etc/kigumi/oidc-client-secret
      label: Sign in with Acme SSO
      secureCookie: true
```

Register the redirect URI `https://kigumi.example.com/oidc/callback` (base URL + mount + `/callback`).

### Providers

**Keycloak.** Create an OpenID Connect client with "Client authentication" on and the "Standard flow"; add the redirect URI above and `https://kigumi.example.com/` as a valid post-logout redirect URI. `issuer: https://<host>/realms/<realm>`. Keycloak sends `preferred_username` (the Keycloak user name), so the default `usernameClaim` works. Logout ends the Keycloak session too.

**Authentik.** Create an OAuth2/OpenID provider (confidential client, redirect URI above) and an application for it. `issuer: https://<host>/application/o/<application slug>/`. Authentik's `preferred_username` is the user's username.

**Microsoft Entra ID.** Register an application (web platform, redirect URI above, a client secret under "Certificates & secrets"). `issuer: https://login.microsoftonline.com/<tenant id>/v2.0`. `preferred_username` is the user principal name (`carol@contoso.com`), so name catalog users after it, or use another claim; it is lowercased here. Entra supports logout through its `end_session_endpoint`.

**Google.** Create an OAuth client of type "Web application" with the redirect URI above. `issuer: https://accounts.google.com`. Google sends no `preferred_username`: use `usernameClaim: email` and name catalog users after the address. Google has no logout endpoint, so logout is local only.

**Dex.** See `../examples/demo/dex.yml`. Dex has no logout endpoint either.

Choose a `usernameClaim` the provider controls. Some providers let users edit their own profile claims; whoever can change the claim can sign in as another kigumi user.

## Sessions, cookies and logout

- Sessions are server-side in `<data dir>/sessions.json` (mode `0600`), keyed by the SHA-256 of the cookie value, so the file does not contain live cookies; it does contain each session's ID token (kept for logout) and profile. The file is rewritten atomically on each sign-in and sign-out and survives plugin restarts; expired sessions are dropped on the next write. A corrupt file is logged and replaced. Delete it to sign everyone out.
- `kigumi_oidc` (`Path=/`, `HttpOnly`, `SameSite=Lax`) holds 32 random bytes. `kigumi_oidc_flow` (`Path=<mount>`, 10 minutes) exists only during a sign-in. Both are declared in the manifest (`auth.cookies`), so core asks this plugin about requests that carry them and strips them from requests to every other plugin. The plugin is not asked about anonymous requests (`auth.anonymous: false`) and ignores `Authorization` headers: API clients use another provider, such as auth-basic.
- `POST <mount>/logout` (`ui.logout`) deletes the session and the cookie. If the provider's discovery has an `end_session_endpoint`, the browser then goes there (RP-initiated logout) with `id_token_hint`, `client_id` and `post_logout_redirect_uri`, so the provider session ends too; otherwise it goes to `/`.
- Sign-ins in progress are in memory, at most 10000 at a time.

## Running outside core

In managed mode core sets everything through `KIGUMI_*` environment variables. For an external service: `KIGUMI_TOKEN` and a data directory (`KIGUMI_DATA_DIR` or `--data-dir`) are required, the listen address comes from `KIGUMI_LISTEN` (`unix:<path>`) or `-listen` (default `127.0.0.1:9105`), and `redirectURL` must be set unless `KIGUMI_BASE_URL` is. Every request must carry `Authorization: Bearer <KIGUMI_TOKEN>`. Run `auth-oidc -h` for usage.

## Security notes

- Tokens, codes, cookie values and the client secret are never logged; the log names the user on sign-in and sign-out, and provider error codes.
- `state` is bound to the browser by the flow cookie and used once, so a callback URL from another browser (login CSRF) or a replayed one fails.
- `secureCookie: true` behind HTTPS.
- Protect the data directory: `sessions.json` holds ID tokens and profiles.

## Build and test

```sh
make build   # writes bin/auth-oidc
make test    # go vet and go test -race
```

The tests run the whole flow against a fake provider in the test process (discovery, JWKS with key rotation, a token endpoint that checks PKCE and client authentication).
