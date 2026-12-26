# auth-oidc

Single sign-on for [kigumi](https://kigumi.sadman.xyz/kigumi) with any OpenID Connect provider: Keycloak, Microsoft Entra ID, Google, Authentik, Dex and others.

- It uses the standard flow: authorization code with PKCE, for public and confidential clients.
- kigumi keeps the sessions, so its session rules apply. Open sessions keep working while the provider is down.
- Signing out of kigumi also signs people out at the provider, and the other way round, where the provider supports it.

## Quick start

1. **Register a client at your provider,** with the redirect URI `https://kigumi.example.com/oidc/callback`.
2. **Save the client secret in a file** that only kigumi's user can read.
3. **Add the plugin** to `kigumi.yml`:

   ```yaml
   apiVersion: kigumi/v1

   server:
     baseUrl: https://kigumi.example.com   # the address people open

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

4. **Add a catalog `User` for each person,** named after their user name, with their groups in `memberOf`.
5. **Limit who can sign in,** if anyone can get an account at your provider. See [Who may sign in](#who-may-sign-in).
6. **Optional:** register `https://kigumi.example.com/oidc/backchannel-logout` as the client's back-channel logout URL. Signing out at the provider then signs people out of kigumi.

## Providers

| Provider | `issuer` | Signs out at the provider | Back-channel logout |
|---|---|---|---|
| [Keycloak](#keycloak) | `https://<host>/realms/<realm>` | Yes | Yes |
| [Microsoft Entra ID](#microsoft-entra-id) | `https://login.microsoftonline.com/<tenant id>/v2.0` | Yes | No |
| [Google](#google) | `https://accounts.google.com` | No | No |
| Authentik | `https://<host>/application/o/<app slug>/` | Yes | Yes |
| Dex | Your Dex URL | No | No |

For Authentik, make a confidential OAuth2/OpenID provider and an application. For Dex, see the [demo](../examples/demo).

> [!IMPORTANT]
> Choose a `usernameClaim` your provider controls. If users can edit that claim themselves, they can sign in as someone else.

### Keycloak

Turn on client authentication and the standard flow. Add `https://<your kigumi>/` as a post-logout redirect URI.

### Microsoft Entra ID

Register a Web platform app with a client secret. To make `carol@contoso.com` the user `carol`:

```yaml
config:
  usernameClaim: upn
  usernameDomains: [contoso.com]
```

A multi-tenant app also needs `allow: {tid: [<tenant id>]}`. Without it, people from any tenant can sign in.

### Google

Register a Web application client. Anyone can have a Google account, so limit who can sign in to your Google Workspace domain:

```yaml
config:
  usernameClaim: email
  emailDomains: [corp.example]
  allow: { hd: [corp.example] }
```

## Who may sign in

**Everyone the provider vouches for can sign in, unless you limit it.** That is fine when only your organisation's people have accounts there, such as in your own Keycloak realm, Okta org or Dex. It isn't when anyone can sign up, such as at Google or with a multi-tenant Entra app.

```yaml
config:
  allow:
    hd: [corp.example]          # Google Workspace domain
    # tid: [<tenant id>]        # Entra tenant
  emailDomains: [corp.example]  # verified email addresses in these domains only
```

- **`allow`:** every claim you list must match one of its values. If the claim is a list, one of its elements must match.
- **`emailDomains`:** the address must be in one of these domains. The provider must also mark it verified, with `email_verified: true`. With `usernameClaim: email`, it must always be verified.

The plugin checks the rules at every sign-in. With [`lookup`](#when-people-change-or-leave), it checks them again whenever the provider sends a new ID token. An account that no longer passes is signed out, and its API tokens stop.

### User names

A user name has lowercase letters, digits, `.`, `_` and `-`. It has at most 63 characters, and starts and ends with a letter or digit. The plugin lowercases the claim first.

An email address isn't a user name. Set `usernameDomains` to take the domain off: `carol@corp.example` becomes `carol`, and an address in any other domain can't sign in. With `usernameClaim: email`, `emailDomains` is used when you leave `usernameDomains` out.

### People from outside

Give partners and other outsiders a plugin of their own, with an [identity prefix](../../kigumi/docs/configuration/plugins.md) (`plugins[].identity.prefix`). Their names then start with it, as in `partner.carol`, so they can never be taken for your own people. Don't add their domain to this plugin.

## One account per user name

A user name belongs to the account at the provider that first signed in with it. The plugin tells accounts apart by their `sub`. Any other account with that name is refused, and the plugin logs a warning.

Without this, two people could share one kigumi user, with its groups, sessions and API tokens:

- With several domains, `carol@corp.example` and `carol@acme.example` are both `carol`.
- The provider may give a departed person's name to a new hire.
- People may be able to change their own name at the provider.

### Give a name to another account

For example, a new hire gets the name of someone who left:

1. End the old user's sessions.
2. Revoke their API tokens.
3. Release the name:

   ```sh
   curl -X DELETE https://kigumi.example.com/api/oidc/subjects/carol -H 'Authorization: Bearer kgm_...'
   ```

The next account that signs in as `carol` takes the name.

Releasing needs the permission `auth-oidc.usernames.manage`. It starts with the plugin's name in `kigumi.yml`. With no permission plugin, nobody can release names.

From a browser session it also needs a [recent sign-in](../../kigumi/docs/configuration/sign-in.md#asking-for-a-recent-sign-in). An API token doesn't, because making the token already did.

**Back up the plugin's records.** They say which account has which name. If they are lost, each name goes to the next account that signs in with it.

The plugin also gives the `sub` to kigumi, as a copy. [catalog-source-signins](../catalog-source-signins/README.md) shows it on the user as `kigumi/idp-subject.<plugin name>`.

## Groups

By default the plugin hands over no groups. With `auth.users: catalog`, people with a `User` entity get their groups from it, whatever you set here.

To use the provider's groups, name the ID token claim that has them. Ask the provider to send it too, often with a `groups` scope or a groups claim in the app's token settings:

```yaml
config:
  groups: { claim: groups, as: mapped }
```

| `as` | What the provider's groups become | Use it when |
|---|---|---|
| `mapped` (default) | The kigumi groups you map them to. Others are dropped. | They are ids, such as Entra's object ids, or you don't choose the names there. |
| `names` | The kigumi group of the same name. | You control the group names, as in your own Keycloak or Dex. |

**With `mapped`,** a catalog `Group` lists the provider's ids in the annotation `kigumi/idp-group.<plugin name>`:

```yaml
kind: Group
metadata:
  name: platform
  annotations:
    kigumi/idp-group.auth-oidc: 3f2b9c1e-7d4a-4a52-9b1e-0c8d5e6f7a81
```

**With `names`,** `dev` becomes `group:default/dev`, or `group:default/<prefix>.dev` with an identity prefix. Names kigumi can't use are dropped, by the same rules as [user names](#user-names).

**More than 500 groups count as none.** So does a token that leaves the groups out because there are too many, as Entra does. The plugin logs a warning.

Without `lookup`, a session keeps the groups it signed in with. With it, sessions and API tokens follow group changes.

## When people change or leave

Set `lookup: true`, so that kigumi follows what happens at your provider:

```yaml
config:
  lookup: true
  identityRefresh: 1h
```

Allow refresh tokens (`offline_access`) for kigumi's client at the provider. OpenID Connect has no standard way to ask who a user is now, so the plugin keeps the refresh token of each user's latest sign-in and uses it to ask.

It asks when what it knows of a signed-in user is older than `identityRefresh`. It also asks about the owners of API tokens, at most hourly (`auth.credentials.ownerRefresh`).

| The provider | What happens |
|---|---|
| Sends new tokens | The user is still active. Name, email and groups from the new ID token apply to open sessions and API tokens. With no ID token, they stay as they were. |
| Refuses (`invalid_grant`) | The user was disabled or removed, or the grant ended. Sessions end, and API tokens stop until the user signs in again. |
| Sends an account that no longer passes [the rules](#who-may-sign-in), or has another user name | The same. |
| Is down | kigumi keeps what it knew. Session checks ask again after 5 minutes. |

So someone removed from a group at the provider loses it in kigumi within `identityRefresh`. Back-channel logout ends sessions at once.

**Without `lookup`,** or for a user with no refresh token, API tokens stop 30 days after the user was last seen signed in (`auth.credentials.ownerMaxIdle`).

The refresh token goes only to the provider's token endpoint. The plugin stores it encrypted.

### The key for refresh tokens

With no `keyFile`, the plugin makes the key `grants.key` in its data directory. For production, and when several replicas of the plugin run, give it a file:

```yaml
config:
  lookup: true
  keyFile: /run/secrets/kigumi-oidc-key
```

The file needs at least 32 bytes, such as the output of `openssl rand -hex 32`. Every replica needs the same one. Without `keyFile`, each replica makes its own, and only the first gets to work.

A replica whose key the other running replicas don't know signs nobody in and isn't ready, so its traffic goes to the others. `kigumi plugins status auth-oidc` shows it as `KeyShared`. Give the replica the right file and it goes on. A replica that crashed counts as running for up to 90 seconds.

To change the key:

1. **When several replicas run,** first add the new file to `previousKeyFiles` on every replica, so that all of them can read it.
2. Name the new file in `keyFile`, and list the old one under `previousKeyFiles`.

Each refresh token moves to the new key when it is next used. Remove the old key when everyone has signed in again since.

If a key is missing, `kigumi plugins status auth-oidc` shows it as `GrantsReadable`. Those people stay signed in, but kigumi can't follow them at the provider until they next sign in.

## Configuration

| Key | Default | Description |
|---|---|---|
| `issuer` | required | The provider's issuer URL. Must be HTTPS, except on localhost. |
| `clientId` | required | Client ID registered at the provider. |
| `clientSecretFile` | none | File with the client secret. Leave out for a public client. |
| `scopes` | `[openid, profile, email]` | Must include `openid`. |
| `usernameClaim` | `preferred_username` | ID token claim used as the [user name](#user-names). |
| `usernameDomains` | see description | Domains the claim must be in, taken off the user name. Defaults to `emailDomains` with `usernameClaim: email`, which needs one of the two. |
| `allow` | none | Claims a user must have [to sign in](#who-may-sign-in): each claim name with its allowed values. |
| `emailDomains` | none | Domains of the verified email addresses that can sign in. |
| `groups` | none | `claim` is the ID token claim with the user's groups. `as` is `mapped` or `names`. See [Groups](#groups). |
| `label` | `Sign in with SSO` | Button text on the sign-in page. |
| `icon` | `key` | Button [icon](../ui-shell/docs/plugin-pages.md#icons). |
| `sessionTTL` | `12h` | Longest a session lasts. kigumi's `auth.sessions` can end it sooner. |
| `lookup` | `false` | [Follow the provider](#when-people-change-or-leave) while people are signed in. Adds the `offline_access` scope. |
| `identityRefresh` | `1h` | With `lookup`, how old what kigumi knows of a signed-in user can get. At least `1m`, or `0` for never. |
| `keyFile` | none | With `lookup`, file with [the key](#the-key-for-refresh-tokens) that encrypts refresh tokens. Set it when several replicas run. |
| `previousKeyFiles` | `[]` | Keys used before `keyFile`, while you change it. |
| `redirectURL` | `<baseUrl>/oidc/callback` | Callback URL, if it must differ. |
| `postLogoutRedirectURL` | `<baseUrl>/` | Where the provider sends people after sign-out. |

### Time zones

If the provider sends the standard `zoneinfo` claim (scope `profile`) with a zone such as `Europe/Berlin`, kigumi takes it as the person's zone. An offset such as `+01:00` is ignored.

With [catalog-source-signins](../catalog-source-signins/README.md) it becomes `spec.profile.timezone` of their `User`. kigumi uses it for what it sends them, until they choose a zone themselves.

## Security

- **Protect the plugin's records.** They hold ID tokens, which the plugin needs to sign people out at the provider. The records are in `store.db` in the data directory, or in [PostgreSQL](../../kigumi/docs/configuration/database.md).
- **To sign everyone out,** run `kigumi plugins exec auth-oidc sign-out`. It works while kigumi runs, within a minute.
- **ID tokens are fully checked:** signature, issuer, audience, expiry and nonce. `none` and HMAC algorithms are refused.
- **A sign-in finishes only in the browser that started it,** and only once.
- **Tokens, codes, cookies and the client secret are never logged.**
- **Back-channel logout tokens** are checked like ID tokens, and each is accepted once.

Before something sensitive, such as making an API token, kigumi asks people to confirm it's them. The plugin then has the provider sign them in again. It refuses an answer that shows an earlier sign-in (`auth_time`). A provider that sends no `auth_time` is trusted to have asked.

For a security review, read [How auth-oidc signs users in](docs/security.md).

## Metrics

kigumi adds these to `/_kigumi/metrics` with `plugin="auth-oidc"`, along with [the SDK's metrics](../sdk/README.md#the-sdks-metrics). It counts started sessions itself, in `kigumi_auth_signins_total`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `auth_oidc_callbacks_total` | counter | `result` | Sign-ins that came back from the provider, by [how they ended](#why-sign-ins-fail). |
| `auth_oidc_refreshes_total` | counter | `result` (`refreshed`, `gone`, `error`) | Times `lookup` asked the provider who a user is now. `gone`: it no longer vouches for them, or they no longer pass the rules. |

To see whether the provider is slow or failing, look at `http_client_request_duration_seconds` with its address in `server_address`.

### Why sign-ins fail

| `result` | Meaning |
|---|---|
| `success` | Signed in. |
| `state_invalid` | The sign-in expired, or was started elsewhere. |
| `denied` | The user cancelled, or the provider refused (`access_denied`). |
| `idp_error` | Another error from the provider, or no code. |
| `idp_unreachable` | The provider's discovery document couldn't be read. |
| `exchange_failed` | The provider didn't take the code. |
| `token_invalid` | The ID token didn't pass the checks. |
| `not_admitted` | A rule in `allow` or `emailDomains` refused the account. |
| `reauth_refused` | Asked to sign the person in again, the provider sent an earlier sign-in. |
| `no_username` | The user name claim is missing, or kigumi can't use it. |
| `subject_conflict` | The user name [belongs to another account](#one-account-per-user-name). |
| `login_expired` | kigumi's own sign-in expired meanwhile. |
| `core_unavailable` | kigumi couldn't take the sign-in. |
| `store_unavailable` | The plugin's [records](docs/security.md#when-the-database-is-away) couldn't be read or saved, or this replica has [another key](#the-key-for-refresh-tokens) than the others. |
| `internal` | Something else went wrong in the plugin. |

## Development

```sh
make build
make test     # runs the whole flow against a fake provider
```
