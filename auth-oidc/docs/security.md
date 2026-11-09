# How auth-oidc signs users in

The sign-in flow, token checks, sessions and cookies in detail, for security reviews.

## How it works

kigumi keeps the sessions (manifest `auth.sessions: core`); this plugin signs users in through the provider and hands each sign-in to kigumi.

1. kigumi's sign-in starts at `/_kigumi/login?provider=auth-oidc&next=<path>`, which gives the browser kigumi's login cookie and sends it to `GET <mount>/login?login=<id>` (the manifest's `ui.entry`, default mount `/oidc`; `GET` only, like `/callback`). Reached without a login id, the page sends the browser to kigumi to start one.
2. The plugin reads the provider's discovery document, remembers a fresh `state`, `nonce` and PKCE verifier (S256) with the login id, and redirects to the provider. It sets no cookie.
3. The provider sends the browser back to `<mount>/callback`. The plugin takes the sign-in of `state` (one use only, within 10 minutes), redeems the code at the token endpoint with the PKCE verifier and the client credentials, and verifies the ID token:
   - signature with a key from the provider's JWKS (`RS256`, `RS384`, `RS512`, `PS256`, `PS384`, `PS512`, `ES256`, `ES384`, `ES512`; never `none` or HMAC), and an algorithm the provider announces;
   - `iss` equal to the discovered issuer, `aud` containing `clientId` (and `azp` equal to it when present or when there are several audiences);
   - `exp`, `iat` and `nbf` with one minute of clock skew;
   - `nonce` equal to the one sent.
4. The user name is the `usernameClaim` claim (default `preferred_username`), lowercased, which must match `^[a-z0-9._@-]{1,128}$`. It never contains `:` or `/`, so it cannot pose as another entity ref. A missing or unusable claim shows an error page.
5. The plugin records the sign-in under a random handle and hands kigumi the user (`sub` the user name, `name` and `email` from the ID token), the handle as `externalId`, and `notAfter` `sessionTTL` from now (`POST /_kigumi/login/tickets`). The browser goes on to kigumi, which redeems the ticket only together with the login cookie of the browser that started the sign-in, so a callback URL from another browser (login CSRF) or a replayed one fails, and then sets its session cookie.

kigumi turns the name into `user:default/<user name>`. Groups do not come from the provider: with `auth.users: catalog` in `kigumi.yml`, kigumi takes them, and the profile, from the matching catalog `User` entity, so add one per person (`metadata.name` = the user name).

Discovery is cached for an hour and the JWKS until a token names a key id it does not have (key rotation), with refetches for unknown key ids at most every 10 seconds, and at the latest after an hour. Both are fetched on first use, not at start, so the plugin starts, and existing sessions keep working, while the provider is down.

Errors at the provider (`error=access_denied` when the user cancels, and so on), an expired or unknown `state`, a failed code exchange or a rejected token show a "Sign-in failed" page in the bare kigumi shell, with the same Content-Security-Policy as auth-basic's login page and a "Try again" link. Only fixed messages and well-formed error codes are shown; details go to the log.

## Sessions and logout

- kigumi keeps the session and its cookie, so its `auth.sessions` policy (idle timeout, maximum age, sessions per user) applies. The plugin answers `authenticate` with no identity for every request: it accepts no bearer tokens, so API clients use another provider, such as auth-basic.
- Sign-ins are kept in `<data dir>/signins.json` (mode `0600`), rewritten atomically on each change, with each one's user, profile, the provider's `sub` and `sid`, and the ID token (kept for logout). Expired ones are dropped on the next write; a corrupt file is logged and replaced. A `sessions.json` left by an older version is deleted at start.
- kigumi checks every minute (`auth.revalidate: 1m`) that a session's sign-in still stands here, so deleting `signins.json` signs its users out within a minute.
- Signing out in kigumi (`POST /_kigumi/logout`) ends the session; kigumi then tells the plugin (`auth.logout`), which drops the sign-in and, if the provider's discovery has an `end_session_endpoint`, has kigumi send the browser there (RP-initiated logout) with `id_token_hint`, `client_id` and `post_logout_redirect_uri`, so the provider session ends too.
- Back-channel logout: the provider posts a logout token to `POST <mount>/backchannel-logout` when a user signs out there. It is verified as an ID token is (signature, `iss`, `aud`, `iat`, `exp` when present), and must carry the `http://schemas.openid.net/event/backchannel-logout` event, `sub` or `sid`, a `jti` and no `nonce`, so an ID token cannot pass for one. A token without `exp` is accepted for 10 minutes after `iat`, and each `jti` once. The sign-ins it names (by `sid` and `sub`, as far as it names them) end here, and the plugin asks kigumi to end their sessions (`POST /_kigumi/sessions/end`). If kigumi cannot be told, the session ends at its next check, within a minute. A refused token gets `400 {"error":"invalid_request"}`.
- Sign-ins in progress are in memory, at most 10000 at a time.

## Security notes

- Tokens, codes, cookie values and the client secret are never logged; the log names the user on sign-in and sign-out, and provider error codes.
- `state` is used once, and the sign-in finishes only in the browser holding kigumi's login cookie for it.
- Protect the data directory: `signins.json` holds ID tokens and profiles.
