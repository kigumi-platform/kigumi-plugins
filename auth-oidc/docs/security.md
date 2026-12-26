# How auth-oidc signs users in

The sign-in flow, token checks, sessions and files in detail, for security reviews. To set the plugin up, read the [README](../README.md).

The plugin signs users in through the provider and hands each sign-in to kigumi, which keeps the session. The plugin sets no cookies.

## The sign-in flow

1. **kigumi starts it** at `/_kigumi/login`. It gives the browser a login cookie and sends it to the plugin's `/oidc/login?login=<id>`. Without a login id, the plugin sends the browser back to kigumi to get one.
2. **The plugin sends the browser to the provider,** with a fresh `state`, `nonce` and PKCE challenge (S256). It keeps them in its [records](#records) with the login id, so any replica of the plugin can finish the sign-in.
3. **The provider sends the browser back** to `/oidc/callback`. The plugin looks up the `state`, which works once and for 10 minutes.
4. **The plugin redeems the code** at the token endpoint, with the PKCE verifier and the client credentials. It [checks the ID token](#id-token-checks), who [may sign in](../README.md#who-may-sign-in), and that the user name [isn't another account's](../README.md#one-account-per-user-name).
5. **It hands the user to kigumi** (`POST /_kigumi/login/tickets`), with a random handle for the sign-in and the latest time the session can end (`sessionTTL`).
6. **kigumi sets its session cookie,** but only in the browser with the login cookie of step 1.

So a callback URL from another browser (login CSRF) fails, and so does a replayed one.

At most about 10,000 sign-ins can be in progress at once, over all replicas.

### ID token checks

- **Signature:** by a key from the provider's JWKS, with an algorithm the provider announces. `RS*`, `PS*` and `ES*` (256, 384, 512) are accepted, never `none` or HMAC.
- **`iss`:** the discovered issuer.
- **`aud`:** contains `clientId`. `azp` must equal it when present, or when there are several audiences.
- **`exp`, `iat`, `nbf`:** with one minute of clock skew.
- **`nonce`:** the one the plugin sent.

### The user name

The user name is the `usernameClaim`, lowercased, without its domain when `usernameDomains` is set. It must match:

```text
^[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?$
```

It never contains `:`, `/` or `@`, so it can't pose as another entity. kigumi makes `user:default/<user name>` of it. A missing or unusable claim shows an error page.

By default no groups come from the provider. See [Groups](../README.md#groups).

### Confirming it's you

When kigumi asks someone to confirm it's them, the plugin sends `prompt=login` and `max_age=0`. It gives kigumi the `auth_time` of the ID token. An `auth_time` from before the request is refused, because the provider didn't ask. A provider that sends no `auth_time` is trusted to have asked.

### Errors

A failed sign-in shows a "Sign-in failed" page with a "Try again" link. It shows only fixed messages and well-formed error codes. Details go to the log.

## When the provider is down

Discovery and keys are fetched when first needed, not at start. So the plugin starts without the provider, and open sessions keep working.

- **Discovery** is kept for an hour.
- **Keys** are kept for up to an hour. A token with an unknown key id makes the plugin fetch them again, at most every 10 seconds.

## Sessions

kigumi keeps the session and its cookie, so its `auth.sessions` rules apply: idle timeout, maximum age and sessions per user.

Every minute at most, kigumi asks the plugin whether a session's sign-in still stands. `kigumi plugins exec auth-oidc sign-out` ends every sign-in, so everyone who signed in here is signed out within a minute.

**The plugin accepts no bearer tokens.** API clients need another plugin, such as auth-token or auth-basic.

## Signing out

### From kigumi

kigumi ends the session, then tells the plugin, which drops the sign-in. If the provider has an `end_session_endpoint`, the browser goes there, so the session at the provider ends too. The request has `id_token_hint`, `client_id` and `post_logout_redirect_uri`.

### From the provider

With back-channel logout, the provider posts a logout token to `/oidc/backchannel-logout`. The plugin checks:

- signature, `iss`, `aud`, `iat`, and `exp` when present, as for an ID token
- the event `http://schemas.openid.net/event/backchannel-logout`
- a `sub` or a `sid`, and a `jti`
- no `nonce`, so an ID token can't pass for a logout token

Each `jti` is accepted once, over all replicas. A token without `exp` works for 10 minutes after its `iat`. A refused token gets `400 {"error": "invalid_request"}`. A token that another replica is working on gets `503`, so the provider can send it again.

The plugin then ends the matching sign-ins, and asks kigumi to end their sessions. If kigumi can't be told, a session ends at its next check, within a minute.

## Records

The plugin keeps its records in `store.db` in the data directory, or in [PostgreSQL](../../../kigumi/docs/configuration/database.md). Protect them.

| Record | Holds |
|---|---|
| Sign-ins | Each sign-in's user, profile, `sub`, `sid` and ID token. Expired ones are deleted within a minute. |
| Sign-ins in progress | The login id, `nonce` and PKCE verifier, for 10 minutes. The `state` is a hash. Nobody can sign in with these alone: that also takes the authorization code, which only the user's browser gets. |
| Used logout tokens | A hash of each `jti`, until the token is too old to be accepted. |
| User names | Which account at the provider each user name belongs to. |
| Refresh tokens | With `lookup`, one per user, encrypted with AES-256-GCM. Each is bound to its user. |

The key for refresh tokens is never in the database. It is `keyFile`, or `grants.key` in the data directory. So a copy of the database alone gives nobody the tokens. Replicas of the plugin compare a fingerprint of the key in the database, and one with [another key](../README.md#the-key-for-refresh-tokens) is not ready.

A refresh token is used by one replica of the plugin at a time. Many providers replace it on each use, and take a second use for theft.

### When the database is away

- **Nobody can sign in here.** The page says that sign-in is unavailable. A sign-in in progress can be finished once the database is back, within its 10 minutes.
- **Open sessions go on for a while.** The plugin answers `503`, and kigumi keeps what it knew for up to two checks, then refuses the requests.
- **A logout from the provider** is answered with `503`, so the provider can send it again.

## Logs

Tokens, codes, cookie values and the client secret are never logged. The log has the user at sign-in and sign-out, and the provider's error codes.
