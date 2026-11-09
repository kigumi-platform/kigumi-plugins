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
| Microsoft Entra ID | `https://login.microsoftonline.com/<tenant id>/v2.0` | Web platform app with a client secret. User names are the user principal name, such as `carol@contoso.com`. No back-channel logout |
| Google | `https://accounts.google.com` | Web application client. Set `usernameClaim: email`. Sign-out is local only |
| Authentik | `https://<host>/application/o/<app slug>/` | Confidential OAuth2/OpenID provider plus an application. Set the back-channel logout URL |
| Dex | your Dex URL | See the [demo](../examples/demo). Sign-out is local only, no back-channel logout |

> [!IMPORTANT]
> Choose a `usernameClaim` your provider controls. If users can edit that claim themselves, they can sign in as someone else.

## Configuration

| Key | Default | Description |
|---|---|---|
| `issuer` | required | The provider's issuer URL. Must be HTTPS, except on localhost |
| `clientId` | required | Client ID registered at the provider |
| `clientSecretFile` | none | File with the client secret. Leave out for a public client |
| `scopes` | `[openid, profile, email]` | Must include `openid` |
| `usernameClaim` | `preferred_username` | ID token claim used as the kigumi user name |
| `label` | `Sign in with SSO` | Button text on the sign-in page |
| `icon` | `key` | Button [icon](../ui-shell/docs/plugin-pages.md#icons) |
| `sessionTTL` | `12h` | Longest a session lasts. kigumi's `auth.sessions` policy can end it sooner |
| `redirectURL` | `<baseUrl>/oidc/callback` | Callback URL, if it must differ |
| `postLogoutRedirectURL` | `<baseUrl>/` | Where the provider sends users after sign-out |

## Security

- ID tokens are checked for signature, issuer, audience, expiry and nonce. `none` and HMAC algorithms are refused.
- Sign-ins are bound to the browser that started them and can't be replayed.
- Tokens, codes, cookies and the client secret are never logged.
- kigumi keeps the sessions. The plugin keeps each sign-in's ID token, for sign-out at the provider, in its data directory: protect it. Deleting `signins.json` signs its users out within a minute.
- Back-channel logout tokens are checked like ID tokens, must carry the logout event and no nonce, and are accepted once.

The full flow, token checks and session handling are in [docs/security.md](docs/security.md).

## Development

```sh
make build
make test     # runs the whole flow against a fake provider
```
