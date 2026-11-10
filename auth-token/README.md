# auth-token

Personal API tokens for [kigumi](https://kigumi.sadman.xyz/kigumi). People make tokens on their own page and give them to scripts, CI jobs and other tools, which then call kigumi's API as that person.

## Features

- **A token acts as its owner.** It can do what its owner may do, and no more. Every permission check applies as it does in the browser.
- **Self-service.** Users make and revoke tokens from **API tokens** in the user menu. Each token has an optional name and shows when it was made, when it expires and when it was last used.
- **Every token expires.** You set the longest a token may last. Expired tokens stay listed for 30 days, then are deleted.
- **Shown once, stored hashed.** A token is shown only when it is made. Only its SHA-256 hash is kept.
- **Easy to find in leaks.** Tokens look like `kgm_` followed by 38 letters and digits, and end in a checksum. Secret scanners can find them, and the plugin rejects mistyped ones without looking anything up.
- **No tokens from tokens.** Only someone who signed in some other way can make or revoke tokens. A leaked token cannot make more tokens to outlast its own expiry.
- **Administration.** People with the `auth-token.manage` permission see every user's tokens. They can revoke any token, or all of one person's tokens when that person leaves.
- **Clear failures.** A request with an expired, revoked or mistyped token gets `401`, never guest access.

## Quick start

```yaml
plugins:
  - name: auth-token
    run: ./kigumi-plugins/auth-token/bin/auth-token
```

Install it alongside your sign-in plugins (`auth-oidc`, `auth-basic`). It is not a way to sign in: it only recognises requests that carry its tokens. Then open **API tokens** in the user menu, choose **New token**, and copy the token:

```sh
curl -H "Authorization: Bearer kgm_..." https://kigumi.example.com/_kigumi/me
curl -H "Authorization: Bearer kgm_..." https://kigumi.example.com/api/_cap/catalog.v1/entities
```

The plugin's pages are at `/tokens/` (your tokens) and `/tokens/all` (everyone's, for administrators). Its API, which those pages use, is documented at `/api/tokens/openapi.yml`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `maxLifetimeDays` | `90` | The longest a token may last, in days, up to 366. Every token expires |
| `defaultLifetimeDays` | `30` | How long a new token lasts unless its maker picks otherwise, in days. At most `maxLifetimeDays` |
| `maxPerUser` | `20` | How many unexpired tokens one person may have, up to 100 |

## Permissions

| Permission | Lets a user |
|---|---|
| `auth-token.manage` | See every user's tokens, and revoke any of them. **API tokens** under Administration in the user menu opens this page |

Without a `permission.v1` provider, nobody has it. Everyone who signs in, except guests, may manage their own tokens.

## Groups and leavers

A token acts as its owner with the owner's groups. Where those groups come from depends on kigumi's `auth.users` setting:

- **`auth.users: catalog` (recommended).** Core reads the owner's groups from the catalog on every request. Group changes apply to tokens at once. A person removed from the catalog loses access with all their tokens.
- **`auth.users: auth`.** The plugin remembers the groups the owner had when they last opened the API tokens page. Changes made at your identity provider reach tokens only when the owner opens that page again. Someone who leaves keeps working tokens until they expire. Revoke their tokens from **API tokens** under Administration, or call `DELETE /api/tokens/tokens?user=<ref>` from your offboarding process.

## Security

- Protect the data directory. `tokens.json` holds token hashes, owners and dates. The tokens themselves are not stored, so a copy of the file cannot be used to call the API.
- A token is shown in the browser once, and its page is never cached.
- Making and revoking tokens works only from kigumi's own pages, checked by `Sec-Fetch-Site` or `Origin`, or from outside a browser.
- The plugin logs every token made and revoked, with `audit=true`, the token's id and name, its owner and who revoked it. It never logs the token itself.
- Last use is recorded to the minute and saved every minute.
- For CI, give each pipeline its own named token with a short lifetime.
