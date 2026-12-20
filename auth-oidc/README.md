# auth-oidc

Single sign-on for [kigumi](https://kigumi.sadman.xyz/kigumi) with any OpenID Connect provider: Keycloak, Microsoft Entra ID, Google, Authentik, Dex and others.

## Features

- **Standard, secure flow:** authorization code with PKCE. ID tokens are fully verified.
- **Works with public and confidential clients.**
- **Sessions kept by kigumi:** the operator's session policy, sign-out and session ends apply as for every login.
- **Sign-out at the provider too,** where the provider supports it.
- **Back-channel logout:** signing out at the provider signs the user out of kigumi.
- **Survives provider outages:** existing sessions keep working.
- **Teams from the catalog:** a person's groups and profile come from their catalog `User`.

## Quick start

```yaml
apiVersion: kigumi/v1

server:
  baseUrl: https://kigumi.example.com

auth:
  users: catalog                  # groups and profile from catalog User entities

plugins:
  - name: auth-oidc
    run: ./kigumi-plugins/auth-oidc/bin/auth-oidc
    trustRoot: true
    config:
      issuer: https://sso.example.com/realms/acme
      clientId: kigumi
      clientSecretFile: /etc/kigumi/oidc-client-secret
      label: Sign in with Acme SSO
```

1. Register a client at your provider with the redirect URI `https://kigumi.example.com/oidc/callback`.
2. Save the client secret in a file readable only by kigumi's user, and point `clientSecretFile` at it.
3. Set `server.baseUrl` to the address users open, so the callback lands on the same host.
4. Add a catalog `User` for each person, named after their user name, with their groups in `memberOf`.
5. Optional: register `https://kigumi.example.com/oidc/backchannel-logout` as the client's back-channel logout URL, so signing out at the provider signs users out of kigumi too.

## Providers

| Provider | `issuer` | Notes |
|---|---|---|
| Keycloak | `https://<host>/realms/<realm>` | Turn on client authentication and the standard flow. Add `https://<your kigumi>/` as a post-logout redirect URI, and set the back-channel logout URL |
| Microsoft Entra ID | `https://login.microsoftonline.com/<tenant id>/v2.0` | Web platform app with a client secret. For user names from the user principal name, set `usernameClaim: upn` and `usernameDomains: [contoso.com]` (`carol@contoso.com` is `carol`). A multi-tenant app also needs `allow: {tid: [<tenant id>]}`. No back-channel logout |
| Google | `https://accounts.google.com` | Web application client. Anyone with a Google account can sign in to Google, so limit who may: `allow: {hd: [corp.example]}` for a Google Workspace domain. Set `usernameClaim: email`; its domains are then those of `emailDomains`. Sign-out is local only |
| Authentik | `https://<host>/application/o/<app slug>/` | Confidential OAuth2/OpenID provider plus an application. Set the back-channel logout URL |
| Dex | your Dex URL | See the [demo](../examples/demo). Sign-out is local only, no back-channel logout |

> [!IMPORTANT]
> Choose a `usernameClaim` your provider controls. If users can edit that claim themselves, they can sign in as someone else.

## Who may sign in

Everyone the provider vouches for can sign in, unless you limit it. That is fine for a provider only your organisation's people have accounts at, such as your own Keycloak realm, Okta org or Dex. It is not for one anyone can sign up at, such as Google or a multi-tenant Entra app: limit it with `allow` or `emailDomains`.

```yaml
config:
  allow:
    hd: [corp.example]          # Google Workspace domain
    # tid: [<tenant id>]        # Entra tenant
  emailDomains: [corp.example]  # verified email addresses in these domains only
```

The rules are checked at every sign-in, and again whenever the plugin asks the provider who a user is now (`lookup`): an account that no longer passes them is signed out and loses its API tokens too.

User names must be lowercase letters, digits, `.`, `_` and `-`, at most 63 characters, as kigumi names users. An email address or a user principal name is one only with `usernameDomains`, which takes its domain off: `carol@corp.example` is `carol`. With `usernameClaim: email` they are the `emailDomains`.

## One account per user name

A user name belongs to the account at the provider (its `sub`) that first signed in with it. Another account that comes with the same name is refused, with "Your user name belongs to another account", and the plugin logs a warning. This keeps them from being one kigumi user, with one set of groups, sessions and API tokens:

- with several domains, `carol@corp.example` and `carol@acme.example` are both `carol`;
- the provider may give a departed person's name to a new hire;
- a user may be able to change their own name at the provider.

When the name should go to the other account, such as the new hire, end the old user's sessions and revoke their API tokens, then release the name. Releasing needs the plugin's `.usernames.manage` permission (`auth-oidc.usernames.manage` by default); without a permission plugin nobody may.

```sh
curl -X DELETE https://kigumi.example.com/api/oidc/subjects/carol -H 'Authorization: Bearer kgm_...'
```

The next account that signs in as `carol` takes the name. The bindings are kept in `subjects.json` in the data directory: back it up with it. If it is lost, every name goes to the next account that signs in with it.

The plugin also hands the `sub` to kigumi (auth.v1 `idpSubject`), which passes it to the plugins that hear of sign-ins: [catalog-source-signins](../catalog-source-signins/README.md) shows it on the user as `kigumi/idp-subject.<this plugin's name>`. That is a copy; `subjects.json` decides.

When the provider sends the standard `zoneinfo` claim (part of the `profile` scope) with an IANA zone such as `Europe/Berlin`, the plugin hands it to kigumi as the person's zone (auth.v1 `timezone`). With catalog-source-signins it becomes their User's `spec.profile.timezone`, used for what is sent to them until they choose a zone themselves. An offset such as `+01:00` is left out.

People from another population, such as partners, belong in their own plugin with an identity prefix, not in this one's domains.

For people outside your main directory, such as partners signing in with Google, give this plugin an identity prefix in kigumi.yml. Their user and group names then start with it (`partner.carol`), and can never be taken for your own people's.

## Groups

By default the plugin hands over no groups: with `auth.users: auth`, users have none from it. To use the provider's, set `groups.claim` to the ID token claim that has them, and ask the provider to send it (often a `groups` scope or a groups claim in the app's token settings).

- **`as: mapped`** (default). The groups go to kigumi as the provider's own ids (auth.v1 `idpGroups`), and become kigumi groups only where a catalog `Group` entity lists them in the annotation `kigumi/idp-group.<this plugin's name>`. The others are dropped, so the catalog decides which of the provider's groups mean anything here. Use it for ids that are not names, such as Entra's object ids, and whenever group names at the provider are not yours to choose.

  ```yaml
  kind: Group
  metadata:
    name: platform
    annotations:
      kigumi/idp-group.auth-oidc: 3f2b9c1e-7d4a-4a52-9b1e-0c8d5e6f7a81
  ```
- **`as: names`**. The groups that are kigumi group names (lowercase letters, digits, `.`, `_`, `-`) become the groups of that name, as `group:default/<name>`, or `<prefix>.<name>` with an identity prefix; others are dropped. For a provider whose group names you control, such as your own Keycloak or Dex.

Groups are taken at sign-in, and with `lookup` again from the provider while the user stays signed in (every `identityRefresh`) and whenever kigumi asks about an API token's owner, so open sessions and API tokens follow group changes. Without `lookup`, a session keeps the groups it signed in with. A provider that sends more than 500 groups, or leaves them out of the token as too many (Entra's group overage), hands over none; the plugin logs a warning. With `auth.users: catalog`, users with a `User` entity get its groups instead.

## Configuration

| Key | Default | Description |
|---|---|---|
| `issuer` | required | The provider's issuer URL. Must be HTTPS, except on localhost |
| `clientId` | required | Client ID registered at the provider |
| `clientSecretFile` | none | File with the client secret. Leave out for a public client |
| `scopes` | `[openid, profile, email]` | Must include `openid` |
| `usernameClaim` | `preferred_username` | ID token claim used as the kigumi user name |
| `usernameDomains` | `emailDomains` with `usernameClaim: email`, else none | Domains the username claim must be in, taken off the user name: with `corp.example`, `carol@corp.example` is `carol` and an address in any other domain cannot sign in. Required, or `emailDomains`, with `usernameClaim: email` |
| `allow` | none | Claims a user must have to sign in: claim name to allowed values, any one of which must match (in an array claim, any element). Every listed claim must match. See [Who may sign in](#who-may-sign-in) |
| `emailDomains` | none | Domains of the user's email address that may sign in. The provider must say the address is verified (`email_verified`) |
| `groups` | none | Hand over the groups the provider puts the user in: `claim` is the ID token claim with them (such as `groups`), `as` what kigumi makes of them. See [Groups](#groups) |
| `label` | `Sign in with SSO` | Button text on the sign-in page |
| `icon` | `key` | Button [icon](../ui-shell/docs/plugin-pages.md#icons) |
| `sessionTTL` | `12h` | Longest a session lasts. kigumi's `auth.sessions` policy can end it sooner |
| `lookup` | `false` | Keep each user's refresh token, so open sessions and API tokens follow the provider (see below). Adds the `offline_access` scope |
| `identityRefresh` | `1h` | With `lookup`: how old what kigumi knows of a signed-in user may be before it is taken anew from the provider, at least `1m`, or `0` for never |
| `redirectURL` | `<baseUrl>/oidc/callback` | Callback URL, if it must differ |
| `postLogoutRedirectURL` | `<baseUrl>/` | Where the provider sends users after sign-out |

## Security

- ID tokens are checked for signature, issuer, audience, expiry and nonce. `none` and HMAC algorithms are refused.
- Sign-ins are bound to the browser that started them and can't be replayed.
- Tokens, codes, cookies and the client secret are never logged.
- kigumi keeps the sessions. The plugin keeps each sign-in's ID token, for sign-out at the provider, in its data directory: protect it. Deleting `signins.json` signs its users out within a minute.
- Back-channel logout tokens are checked like ID tokens, must carry the logout event and no nonce, and are accepted once.
- When kigumi asks a user to confirm it's them, such as before making an API token, the plugin asks the provider to sign them in again (`prompt=login`, `max_age=0`) and hands kigumi the ID token's `auth_time`. An answer whose `auth_time` is from before the request is refused: the provider did not ask. A provider that sends no `auth_time` is trusted to have asked.

The full flow, token checks and session handling are in [docs/security.md](docs/security.md).

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="auth-oidc"`; sessions started are core's `kigumi_auth_signins_total`. It serves [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too: its calls to the provider (discovery, keys, the token endpoint) are `http_client_request_duration_seconds` with `server_address` the provider's, so how slow or failing the provider is shows there.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `auth_oidc_callbacks_total` | counter | `result` | Callbacks from the provider that end a sign-in, by how they ended: `success`; `state_invalid` (expired, or started elsewhere); `denied` (the user cancelled or the provider refused, `access_denied`); `idp_error` (another error from the provider, or no code); `idp_unreachable` (discovery failed); `exchange_failed` (the provider did not take the code); `token_invalid` (the ID token did not verify); `not_admitted` (an `allow` rule said no); `reauth_refused` (asked to sign in again, the provider answered with an earlier sign-in); `no_username`; `subject_conflict` (the user name belongs to another account at the provider); `login_expired` (core's sign-in expired meanwhile); `core_unavailable`; `internal` (the sign-in could not be saved) |
| `auth_oidc_refreshes_total` | counter | `result` (`refreshed`, `gone`, `error`) | Refresh tokens redeemed with `lookup` on, to learn who a user is now: `gone` is a provider that no longer vouches for them; answers kept within `identityRefresh` do not ask |

## Development

```sh
make build
make test     # runs the whole flow against a fake provider
```

## Users who change or leave

A session and an API token both act on what the provider said of a user earlier, so kigumi needs to know whether that user still exists at your provider and is still in the same groups. OpenID Connect has no standard call for that. With `lookup: true` the plugin keeps the refresh token of each user's latest sign-in, sealed with a key in `grants.key` in its data directory, and redeems it when what it knows of the user is older than `identityRefresh` (`1h`) at a session check, which kigumi makes every minute, and when kigumi asks about an API token's owner (at most hourly, `auth.credentials.ownerRefresh`):

- The provider issues new tokens: the user is still active. Their name, email and groups from the new ID token apply to their open sessions and their API tokens; a provider that sends no ID token on refresh leaves them as they were.
- The provider refuses it (`invalid_grant`), because the user was disabled or removed, or the grant lapsed or was revoked; or the account no longer passes the sign-in rules, or signs in as another user now: their sessions end and their API tokens stop until they sign in again.
- The provider is down: kigumi keeps what it knew, and the plugin asks again about that user after 5 minutes.

So a user removed from a group at the provider loses it in kigumi within `identityRefresh`, without signing out. Back-channel logout, where the provider supports it, ends sessions at once.

The refresh token is used for nothing else and never leaves the plugin except to the provider's token endpoint. Allow refresh tokens (`offline_access`) for kigumi's client at the provider. Without `lookup`, or for a user with no refresh token, the plugin answers that it cannot tell, and their tokens stop 30 days after they were last seen signed in (`auth.credentials.ownerMaxIdle`).

