# auth-token

API tokens for [kigumi](https://kigumi.sadman.xyz/kigumi). People make tokens on their own page and give them to scripts and tools, which then call kigumi's API as that person; teams make tokens for their service accounts, for CI pipelines and other machines, which act as the account.

## Features

- **A token acts as its owner.** It can do what its owner may do, and no more. Every permission check applies as it does in the browser.
- **Self-service.** Users make, rename and revoke tokens from **API tokens** in the user menu. Each token has an optional name and shows when it was made, when it expires and when and from where it was last used.
- **Every token ends.** You set the longest a token may last, and a token unused for 45 days stops too (`maxIdleDays`), so forgotten tokens die on their own.
- **History.** A token that ended, revoked, reported leaked, expired or unused, stays listed for 90 days (`historyDays`) under **Ended**, with when, why and who revoked it, then is deleted. Every token also records who made it.
- **Leak response.** Administrators paste a leaked token to see whose it is and revoke it; anyone holding tokens, such as a secret scanner, can revoke them without signing in. A fixed prefix and checksum make tokens easy to scan for. See [When a token leaks](#when-a-token-leaks).
- **Limited tokens.** A token can have full access (all you may do), be read only, or be limited to some plugins (read, or read and write, each) and, with a permission plugin, to some of the permissions you hold. kigumi enforces both on every request: it refuses the token other plugins and changes where it may only read (`403 insufficient_scope`), and denies it every permission not on its list, in its own checks and in every plugin's. A token never does more than its owner may. Limits are fixed once the token is made; make a new one to change them. Use read-only tokens for dashboards and reports, and limited ones for CI jobs that touch one plugin.
- **Shown once, stored as a keyed hash.** A token is shown only when it is made. Only its HMAC-SHA256, under a secret key kept apart from the tokens, is stored. Without the key, the token file cannot even confirm that a token found elsewhere is real.
- **Key rotation without downtime.** Tokens made under a previous key keep working, and each moves to the new key the next time it is used.
- **Easy to find in leaks.** Tokens look like `kgm_` followed by 38 letters and digits, and end in a checksum. Secret scanners can find them, and the plugin rejects mistyped ones without looking anything up.
- **No tokens from tokens.** Only someone who signed in some other way can make or revoke tokens. A leaked token cannot make more tokens to outlast its own expiry.
- **Service accounts.** A pipeline gets a token of a service account, a `ServiceAccount` catalog entity its team owns, not of a person: it keeps working when people leave, and has what the account's groups may do. See [Service accounts](#service-accounts).
- **Administration.** People with the `auth-token.tokens.manage` permission see every user's tokens. They can revoke any token, or all of one person's tokens when that person leaves.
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
| `maxPerUser` | `20` | How many tokens in force one person may have, up to 100 |
| `maxIdleDays` | `45` | A token unused this many days, or never used this long after it was made, stops for good, up to 366. `0` turns it off. 45 days follows the CIS control on dormant credentials; raise it for jobs that run less often |
| `historyDays` | `90` | How many days an ended token stays listed, with why and by whom, before it is deleted, 1 to 366. The audit log keeps the full record |
| `keyFile` | unset | File holding the secret key that tokens are hashed with: at least 32 bytes, such as the output of `openssl rand -hex 32`. Unset, the plugin makes `token.key` in its data directory on first start |
| `previousKeyFiles` | `[]` | Key files used before `keyFile`, so tokens made under them keep working while you rotate (see [Rotating the key](#rotating-the-key)) |
| `notify` | see below | What owners are told through a notifications plugin (see [Notifications](#notifications)) |
| `notify.expiryWarningDays` | `[7, 1]` | Tell owners this many days before a token expires or stops for going unused, up to 5 days from 1 to 366. `[]` turns it off |
| `notify.created` | `true` | Tell a service account's team when someone makes it a token |
| `notify.revoked` | `true` | Tell owners when someone else revokes their token |
| `notify.leakGroup` | unset | A group also told when a token is reported leaked, such as `group:default/security` |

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
| `auth-token.tokens.create` | Make tokens. Without it a user keeps, renames and revokes the tokens they have, and the page says to ask an administrator |
| `auth-token.service-account-tokens.create` | Make tokens for the service accounts your groups own. Without it a member still sees, renames and revokes their tokens on **Service account tokens** in the user menu, which every signed-in user has, and the page says to ask an administrator |
| `auth-token.tokens.manage` | See every user's tokens, and revoke any of them; make, see and revoke any service account's tokens. **API tokens** under Administration in the user menu opens this page |

Without a `permission.v1` provider, everyone who signs in, except guests, has `auth-token.tokens.create` and `auth-token.service-account-tokens.create`, and nobody has `auth-token.tokens.manage`. With one, a user has what it grants: permission-rbac's starter set lets everyone make tokens (the `everyone-makes-tokens` binding); bind its `token-maker` role to some groups instead to limit who may. Taking `auth-token.tokens.create` away leaves existing tokens working; revoke them to end them.

## How a token's access is checked

A token can do what its owner may do now, within its scopes and its permission list, and nothing else. kigumi checks every request a token makes in this order; the first check that fails answers.

1. **The token is in force.** It must be known and not ended (revoked, reported leaked, expired, or unused for `maxIdleDays`), or the answer is `401 unauthenticated`.
2. **The owner is still active.** kigumi uses the owner's groups as it knows them now (see [Groups and leavers](#groups-and-leavers)). An owner not seen or confirmed for `auth.credentials.ownerMaxIdle`, or one their sign-in plugin no longer knows, gets `401 reauthentication_required`.
3. **The rate limit.** Each token has its own budget under `server.rateLimit.user`; over it the answer is `429 rate_limited`.
4. **Scopes.** The plugin serving the request must be in the token's scopes: `read` for GET and HEAD, and for the capability operations kigumi's contracts mark as only reading, such as `POST /api/_cap/catalog.v1/check`; `write` for anything else. `*` is every plugin, and `core` is kigumi's own API. Otherwise the answer is `403 insufficient_scope`. `/_kigumi/me` and the navigation always answer, so tools can tell who they are. A full-access token has no scopes and skips this check.
5. **The owner's permissions.** Every permission check runs as the owner, the same as in the browser: opening a plugin (`plugin.access`) and each plugin's own checks. When the owner loses a permission, their tokens lose it on their next request.
6. **The token's permission list.** If the token has a list, every check for a permission not on it is denied, in kigumi's own checks and in every plugin's (reason `credential-permissions`), whatever the owner holds. `plugin.access` is exempt, because scopes decide which plugins a token may open. If kigumi cannot read the permission plugin's answer, it refuses (`502`) rather than pass on an answer it could not narrow.

So a token's access is the owner's access now, cut to its scopes and then to its list. Scopes and lists only ever take away.

**Scopes or permissions?** They limit different things:

- **Scopes** say which plugins a token may call, and whether it may only read (GET and HEAD) or also write. kigumi checks them on the request itself, before any plugin sees it, so they work for every plugin, including ones that check no permissions. On **New token**, **Custom** sets them in the **Plugin** and **Access** table: **Read** is `<plugin>:read`, **Read and write** is `<plugin>:write`, **Kigumi** is `core` and **Everything else** is `*`. The table lists the plugins you may open that publish an API description (manifest `api.openapi`); a token reaches any other plugin only through **Everything else**. **Read only** is `*:read`.
- **Permissions** say which actions a token may take inside the plugins it reaches, such as starting a workflow run (`workflow.run.start`). They work only where a plugin checks that permission, and only with a `permission.v1` provider.

Use scopes to keep a token to the plugins a job needs. Add a permission list when a plugin's read or write is too coarse, such as a CI token that may start workflow runs (`workflow.run.start`) but never stop or delete them. A list holds every permission the token may use, so include the reads it needs too, such as `catalog.entity.read` to find the entity it runs a workflow for. Opening a plugin is the `plugin.access` permission. For a token, the scopes decide it, so it is never put on a permission list. The owner must still hold `plugin.access` (step 5): a scope never opens a plugin its owner may not open.

When a token is made:

- Making one needs `auth-token.tokens.create`. Choosing scopes or a permission list needs no further permission, because they only narrow.
- Making one needs a recent sign-in, as does an administrator looking up another user's token: the user signed in within core's `auth.sessions.recentSignIn` (15 minutes by default). Otherwise the answer is `403 recent_sign_in_required`, and the page asks the user to confirm it's them, sending them to sign in again (`/_kigumi/reauth`) and back. So a stolen browser session cannot turn into a lasting credential. A request made with an API token never counts as recent.
- A scope must name a plugin kigumi runs, `core` or `*`.
- The permissions offered are those another plugin declares that you hold, plus those that apply to resources. You may hold a resource permission for some resources only, and the token can then use it only where you may. Anything else is refused (`400`), including permissions you do not hold, `plugin.access`, and this plugin's own permissions: a token cannot make or manage tokens.
- Without a `permission.v1` provider, nothing checks permissions, so a token can be limited by scopes only.
- Scopes and the permission list are fixed once the token is made. To change them, make a new token.

## Groups and leavers

A token acts as its owner with the owner's groups as they are now, not as they were when the token was made. The plugin keeps no groups: core gives each token request its owner as it knows them.

- **`auth.users: catalog` (recommended).** Core reads the owner's groups from the catalog on every request. Group changes apply to tokens at once. A person removed from the catalog loses access with all their tokens.
- **`auth.users: auth`.** Core uses the groups from the owner's latest signed-in request. When the owner's sign-in plugin can say who a user is now (manifest `auth.lookup`, as auth-basic does), core asks it once what it knows is an hour old (`auth.credentials.ownerRefresh`): group changes reach tokens within the hour, and a user the plugin no longer knows has their tokens refused within the hour too.

Either way, a token stops working (`401 reauthentication_required`) when its owner was neither seen signed in nor confirmed by their sign-in plugin for 30 days (`auth.credentials.ownerMaxIdle`), so someone who leaves loses their tokens without anyone revoking them. A token also works only once its owner has signed in since kigumi started keeping track. To cut someone off at once, choose **Revoke all API tokens** in the ⋮ menu of their catalog page or on **API tokens** under Administration, or call `DELETE /api/tokens/tokens?user=<ref>` from your offboarding process.

A person's catalog page has a **Tokens** card for them and administrators: how many of their tokens are in force, whether they are paused until the person signs in, when the next one expires, when one was last used, and a link to manage them. Others do not see it, unless the catalog's `entityPage.empty` is `show`.

## Service accounts

A CI pipeline should not call kigumi as the person who set it up: their access is too broad, and the pipeline breaks when they leave. Give it a service account's token instead.

1. **Declare the account** in the catalog, reviewed like any other change. `spec.owner` is the team that looks after it; `spec.memberOf` the groups whose access it gets. Owning an account gives it nothing.

   ```yaml
   apiVersion: kigumi/v1
   kind: ServiceAccount
   metadata: { name: deploy-bot, title: Deploy bot }
   spec:
     owner: dev
     memberOf: [deployers]
   ```

2. **Grant it access** as you would a person: its groups' bindings apply, and a RoleBinding may name it (`serviceaccount:default/deploy-bot`).
3. **Make a token.** A member of the owning group opens **Service account tokens** in the user menu, picks the account and makes a token, as with their own: with a recent sign-in, `auth-token.service-account-tokens.create`, and limited, if they like, to what the account holds. Make one token per pipeline: each records who made it, and revoking one stops only that pipeline.

A service account's token:

- **Acts as the account**, with the account's groups as the catalog says now; never as its maker. It does not stop when its maker leaves.
- **Lives while the account does.** kigumi refuses it once the account's entity, or its owner group, is gone from the catalog. An account gone for an hour has its tokens end for good (**Account removed**), so an account made later under the same name never brings them back. No sign-in keeps it alive: it still expires, and stops when unused for `maxIdleDays`.
- **Is the owning team's.** Any member sees, renames and revokes it, with or without the permission to make tokens; nobody else finds it, except those with `auth-token.tokens.manage`.

A service account's catalog page has a **Tokens** card for its owning group's members and administrators: how many tokens are in force, when the next one expires, when one was last used, and a link to manage them. Others do not see it, unless the catalog's `entityPage.empty` is `show`.

**Service account tokens** lists only the accounts your groups own. Administrators find any account's tokens on **API tokens** under Administration: filter by **Service accounts**, pick the account, and revoke one token or all of the account's.

Only one auth plugin may hand over service accounts (manifest `auth.serviceAccounts`); this one does.

## Notifications

With a notifications plugin installed (one that provides `notify.v1`), the plugin tells people about their tokens. A person's tokens are told to them; a service account's to the team that owns it, through the hub's routing (inbox, email, webhook). What you do to your own tokens tells you nothing.

| Topic | When | Severity | Can be turned off |
|---|---|---|---|
| `token-created` | Someone made a token for a service account your team owns | info | `notify.created`, or muted by people |
| `token-expiring` | A token expires, or stops for going unused, within one of `notify.expiryWarningDays`; the later warning replaces the earlier | warning | `notify.expiryWarningDays: []`, or muted by people |
| `token-revoked` | An administrator or a teammate revoked it, one at a time or all of an owner's | warning | `notify.revoked`, or muted by people |
| `token-leaked` | It was reported leaked, by whoever held it or by a user, and revoked; `notify.leakGroup` is told too | danger | No: required |

Tokens are checked for expiry a minute after the plugin starts, then every 15 minutes. Without a notifications plugin nothing is sent and nothing fails.

## When a token leaks

Revoke it first, then find out what it did. Revoking asks whether the token leaked, or may have been seen by others; ticked, the token ends as **Leaked** rather than **Revoked** (`DELETE /api/tokens/tokens/<id>?reason=leaked`), so the history and the audit log (`reason`) tell an incident from routine clean-up.

- **The owner** revokes it on **API tokens**; the list shows each token's first characters (`kgm_7fQa…`) to tell it apart. For a service account's token, any member of the owning group does, on **Service account tokens**.
- **An administrator** pastes it into **Found a leaked token?** on **API tokens** under Administration. It shows whose token it is, who made it, when and from where it was last used, and offers **Revoke**, with leaked ticked. Ended tokens are found too, for `historyDays`, with when, why and who ended them, so a leak report on a token already revoked says so.
- **Anyone who holds it**, such as a secret scanner or someone who found it in a chat, revokes it without signing in:

  ```sh
  curl -X POST https://idp.example.com/api/tokens/revoke \
    -H 'Content-Type: application/json' -d '{"tokens":["kgm_..."]}'
  ```

  The answer is `{"revoked": 1, "alreadyEnded": 0}`: how many it ended, and how many of the others had ended already. A token not made here counts in neither. Up to 100 tokens per call. Holding a token is proof enough to end it, and the call ends nothing else.

Then search the logs for `audit=true` with the token's id: every revocation names who did it (`by`, `token holder` for this endpoint), and core's request logs show what the token called.

## Secret scanning

Tokens are made to be found: a fixed `kgm_` prefix, 32 random base62 characters and a 6-character base62 checksum (CRC32 of everything before it). Add this pattern to your scanner:

```
kgm_[0-9A-Za-z]{38}
```

- **GitHub secret scanning** (custom pattern): secret format `kgm_[0-9A-Za-z]{38}`, before `\A|[^0-9A-Za-z_]`, after `\z|[^0-9A-Za-z_]`. Turn on push protection for it to stop tokens before they land.
- **gitleaks, and GitLab secret detection** (which uses gitleaks rules):

  ```toml
  [[rules]]
  id = "kigumi-api-token"
  description = "kigumi API token"
  regex = '''\b(kgm_[0-9A-Za-z]{38})\b'''
  keywords = ["kgm_"]
  ```

- **Check the checksum** before alerting, to drop look-alikes without calling kigumi:

  ```python
  import zlib
  B62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
  def is_kigumi_token(tok):
      body, want = tok[:-6], tok[-6:]
      n, out = zlib.crc32(body.encode()), ""
      for _ in range(6):
          n, r = divmod(n, 62)
          out = B62[r] + out
      return tok.startswith("kgm_") and len(tok) == 42 and out == want
  ```

Wire the scanner's alert to the revoke endpoint above, so a leaked token is dead minutes after it is pushed.

## Security

- Protect the data directory. `tokens.json` holds token hashes, owners and dates. The tokens themselves are not stored, so a copy of the file cannot be used to call the API. Keep the key in a different place from the file, so one leak does not expose both.
- Tokens are 190 random bits, so a keyed fast hash is enough. Slow password hashes such as bcrypt protect guessable secrets and add nothing here.
- A token is shown in the browser once, and its page is never cached.
- Making and revoking tokens works only from kigumi's own pages, checked by `Sec-Fetch-Site` or `Origin`, or from outside a browser.
- The plugin logs every token made, renamed, revoked and ended unused, with `audit=true`, the token's id and name (old and new for a rename), its owner and who acted. It never logs the token itself.
- An ended token keeps its hash, so a leak report can say it ended, but never works again. Where it was last used from is forgotten when it ends.
- Last use is recorded to the minute and saved every minute, with the address and User-Agent it came from, as core saw them. The list shows them, so an owner can spot a token used from somewhere unexpected. Behind a proxy, list it in core's `server.trustedProxies`, or the address is the proxy's. The address is personal data; it is kept only for the last use and goes when the token does.
- kigumi rate-limits each token on its own (core's `server.rateLimit.user`), apart from its owner's browser, so a runaway script gets `429 rate_limited` without locking its owner out.
- For CI, give each pipeline its own named token with a short lifetime. Make it read only when it only reads.
- kigumi checks a token's scopes on the request the token makes. When the plugin it calls then calls another plugin itself, that call is the plugin's, not the token's, and the token's scopes do not apply to it; its permission list still does, in every permission check made for the token's owner. So a token limited to one plugin can still cause what that plugin does with other plugins on its behalf.
