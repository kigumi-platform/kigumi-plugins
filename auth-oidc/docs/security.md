# How auth-oidc signs users in

The sign-in flow, token checks, sessions and cookies in detail, for security reviews.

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

## Sessions, cookies and logout

- Sessions are server-side in `<data dir>/sessions.json` (mode `0600`), keyed by the SHA-256 of the cookie value, so the file does not contain live cookies; it does contain each session's ID token (kept for logout) and profile. The file is rewritten atomically on each sign-in and sign-out and survives plugin restarts; expired sessions are dropped on the next write. A corrupt file is logged and replaced. Delete it to sign everyone out.
- `kigumi_oidc` (`Path=/`, `HttpOnly`, `SameSite=Lax`) holds 32 random bytes. `kigumi_oidc_flow` (`Path=<mount>`, 10 minutes) exists only during a sign-in. Both are declared in the manifest (`auth.cookies`), so core asks this plugin about requests that carry them and strips them from requests to every other plugin. The plugin is not asked about anonymous requests (`auth.anonymous: false`) and ignores `Authorization` headers: API clients use another provider, such as auth-basic.
- `POST <mount>/logout` (`ui.logout`) deletes the session and the cookie. If the provider's discovery has an `end_session_endpoint`, the browser then goes there (RP-initiated logout) with `id_token_hint`, `client_id` and `post_logout_redirect_uri`, so the provider session ends too; otherwise it goes to `/`.
- Sign-ins in progress are in memory, at most 10000 at a time.

## Security notes

- Tokens, codes, cookie values and the client secret are never logged; the log names the user on sign-in and sign-out, and provider error codes.
- `state` is bound to the browser by the flow cookie and used once, so a callback URL from another browser (login CSRF) or a replayed one fails.
- `secureCookie: true` behind HTTPS.
- Protect the data directory: `sessions.json` holds ID tokens and profiles.
