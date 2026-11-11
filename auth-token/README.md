# auth-token

Personal API tokens for [kigumi](https://kigumi.sadman.xyz/kigumi). People make tokens on their own page and give them to scripts, CI jobs and other tools, which then call kigumi's API as that person.

## Features

- **A token acts as its owner.** It can do what its owner may do, and no more. Every permission check applies as it does in the browser.
- **Self-service.** Users make, rename and revoke tokens from **API tokens** in the user menu. Each token has an optional name and shows when it was made, when it expires and when and from where it was last used.
- **Every token expires.** You set the longest a token may last. Expired tokens stay listed for 30 days, then are deleted.
- **Read-only tokens.** A token made read only can look things up but not change anything: kigumi refuses it anything but `GET` and `HEAD` (`403 read_only`). Use one for dashboards, reports and anything that only reads.
- **Shown once, stored as a keyed hash.** A token is shown only when it is made. Only its HMAC-SHA256, under a secret key kept apart from the tokens, is stored. Without the key, the token file cannot even confirm that a token found elsewhere is real.
- **Key rotation without downtime.** Tokens made under a previous key keep working, and each moves to the new key the next time it is used.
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
| `keyFile` | unset | File holding the secret key that tokens are hashed with: at least 32 bytes, such as the output of `openssl rand -hex 32`. Unset, the plugin makes `token.key` in its data directory on first start |
| `previousKeyFiles` | `[]` | Key files used before `keyFile`, so tokens made under them keep working while you rotate (see [Rotating the key](#rotating-the-key)) |

The key is never put in `kigumi.yml`, which ends up in git, CI logs and support bundles. For production, point `keyFile` at a file only this plugin can read and that is not backed up with the data directory, such as a Kubernetes Secret, a Vault Agent file or a systemd credential:

```yaml
  - name: auth-token
    run: ./kigumi-plugins/auth-token/bin/auth-token
    config:
      keyFile: /run/secrets/kigumi-token-key
```

### Rotating the key

1. Write a new key file, and list the old one under `previousKeyFiles`:

   ```yaml
   config:
     keyFile: /run/secrets/kigumi-token-key-2026
     previousKeyFiles: [/run/secrets/kigumi-token-key-2025]
   ```

2. Each token moves to the new key the first time it is used. When your longest token lifetime (`maxLifetimeDays`) has passed, every token still in force has moved or expired. Remove the old key from `previousKeyFiles` and delete it.

Without the key a token was made under, the token stops working. The plugin logs how many tokens that affects.

## Permissions

| Permission | Lets a user |
|---|---|
| `auth-token.create` | Make tokens. Without it a user keeps, renames and revokes the tokens they have, and the page says to ask an administrator |
| `auth-token.manage` | See every user's tokens, and revoke any of them. **API tokens** under Administration in the user menu opens this page |

Without a `permission.v1` provider, everyone who signs in, except guests, has `auth-token.create` and nobody has `auth-token.manage`. With one, a user has what it grants: permission-rbac's starter set lets everyone make tokens (the `everyone-makes-tokens` binding); bind its `token-maker` role to some groups instead to limit who may. Taking `auth-token.create` away leaves existing tokens working; revoke them to end them.

## Groups and leavers

A token acts as its owner with the owner's groups. Where those groups come from depends on kigumi's `auth.users` setting:

- **`auth.users: catalog` (recommended).** Core reads the owner's groups from the catalog on every request. Group changes apply to tokens at once. A person removed from the catalog loses access with all their tokens.
- **`auth.users: auth`.** The plugin remembers the groups the owner had when they last opened the API tokens page. Changes made at your identity provider reach tokens only when the owner opens that page again. Someone who leaves keeps working tokens until they expire. Revoke their tokens from **API tokens** under Administration, or call `DELETE /api/tokens/tokens?user=<ref>` from your offboarding process.

## Security

- Protect the data directory. `tokens.json` holds token hashes, owners and dates. The tokens themselves are not stored, so a copy of the file cannot be used to call the API. Keep the key in a different place from the file, so one leak does not expose both.
- Tokens are 190 random bits, so a keyed fast hash is enough. Slow password hashes such as bcrypt protect guessable secrets and add nothing here.
- A token is shown in the browser once, and its page is never cached.
- Making and revoking tokens works only from kigumi's own pages, checked by `Sec-Fetch-Site` or `Origin`, or from outside a browser.
- The plugin logs every token made, renamed and revoked, with `audit=true`, the token's id and name (old and new for a rename), its owner and who acted. It never logs the token itself.
- Last use is recorded to the minute and saved every minute, with the address and User-Agent it came from, as core saw them. The list shows them, so an owner can spot a token used from somewhere unexpected. Behind a proxy the address is the proxy's: core trusts no forwarding header. The address is personal data; it is kept only for the last use and goes when the token does.
- kigumi rate-limits each token on its own (core's `server.rateLimit.user`), apart from its owner's browser, so a runaway script gets `429 rate_limited` without locking its owner out.
- For CI, give each pipeline its own named token with a short lifetime. Make it read only when it only reads.
