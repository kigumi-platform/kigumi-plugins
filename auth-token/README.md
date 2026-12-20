# auth-token

API tokens for [kigumi](https://kigumi.sadman.xyz/kigumi). People make tokens on their own page and give them to scripts and tools, which then call kigumi's API as that person; teams make tokens for their service accounts, for CI pipelines and other machines, which act as the account.

## Features

- **A token acts as its owner.** It can do what its owner may do, and no more. Every permission check applies as it does in the browser.
- **Self-service.** Users make, rename and revoke tokens from **API tokens** in Settings (user menu). Each token has an optional name and shows when it was made, when it expires and when and from where it was last used.
- **Every token ends.** You set the longest a token may last, and a token unused for 45 days stops too (`maxIdleDays`), so forgotten tokens die on their own.
- **History.** A token that ended, revoked, reported leaked, expired, unused, signed out or replaced, stays listed for 90 days (`historyDays`) under **Ended**, with when, why and who revoked it, then is deleted. Every token also records who made it.
- **Leak response.** Administrators paste a leaked token to see whose it is and revoke it; anyone holding tokens, such as a secret scanner, can revoke them without signing in. A fixed prefix and checksum make tokens easy to scan for. See [When a token leaks](#when-a-token-leaks).
- **Limited tokens.** A token can have full access (all you may do), be read only, or be limited to some plugins (read, or read and write, each) and, with a permission plugin, to some of the permissions you hold. kigumi enforces both on every request: it refuses the token other plugins and changes where it may only read (`403 insufficient_scope`), and denies it every permission not on its list, in its own checks and in every plugin's. A token never does more than its owner may. Limits are fixed once the token is made; make a new one to change them. Use read-only tokens for dashboards and reports, and limited ones for CI jobs that touch one plugin.
- **Shown once, stored as a keyed hash.** A token is shown only when it is made. Only its HMAC-SHA256, under a secret key kept apart from the tokens, is stored. Without the key, the token file cannot even confirm that a token found elsewhere is real.
- **Key rotation without downtime.** Tokens made under a previous key keep working, and each moves to the new key the next time it is used.
- **Easy to find in leaks.** Tokens look like `kgm_` followed by 38 letters and digits, and end in a checksum. Secret scanners can find them, and the plugin rejects mistyped ones without looking anything up.
- **No tokens from tokens.** Only someone who signed in some other way can make or revoke tokens. A leaked token cannot make more tokens to outlast its own expiry.
- **Command-line sign-in.** `kigumi auth login` gets a token by asking you to authorize it in your browser, where you are signed in already, so nobody copies tokens from a page. See [Signing in from the command line](#signing-in-from-the-command-line).
- **Service accounts.** A pipeline gets a token of a service account, a `ServiceAccount` catalog entity its team owns, not of a person: it keeps working when people leave, and has what the account's groups may do. See [Service accounts](#service-accounts).
- **No stored secrets in CI.** A CI job, such as a GitHub Actions workflow, exchanges the ID token its platform signs for a service account token that lasts an hour (`token-exchange.v1`), when you accept the platform and the account's team trusts that repository and branch. See [Exchanging CI tokens](#exchanging-ci-tokens).
- **Administration.** People with the `auth-token.tokens.manage` permission see every user's tokens. They can revoke any token, or all of one person's tokens when that person leaves.
- **Clear failures.** A request with an expired, revoked or mistyped token gets `401`, never guest access.

## Quick start

```yaml
plugins:
  - name: auth-token
    run: ./kigumi-plugins/auth-token/bin/auth-token
    trustRoot: true
```

Install it alongside your sign-in plugins (`auth-oidc`, `auth-basic`). It is not a way to sign in: it only recognises requests that carry its tokens. Then open **API tokens** in Settings (user menu), choose **New token**, and copy the token:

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
| `cliLogin` | see below | How command-line tools sign in (see [Signing in from the command line](#signing-in-from-the-command-line)) |
| `cliLogin.maxLifetimeDays` | `maxLifetimeDays` | The longest a command-line tool's token may last, in days, at most `maxLifetimeDays`. A tool that asks for more gets `400` naming the limit; one that asks for nothing gets the shorter of `defaultLifetimeDays` and this |
| `cliLogin.device` | `true` | Allow the device flow, for machines without a browser. `false` leaves only the browser flow: a device start gets `400`, and `/tokens/device` says it is turned off (see [Security](#security)) |
| `federation` | see below | Which platforms' tokens CI jobs may exchange for service account tokens (see [Exchanging CI tokens](#exchanging-ci-tokens)) |
| `federation.issuers` | `[]` | The issuers accepted, up to 16: each with `issuer`, as its tokens' `iss` says it; `audience`, what their `aud` must hold, such as this site's URL; optional `name` for metrics and lists; `jwksUrl` when it publishes no discovery document; `caFile`, a PEM file of the CAs its endpoints' certificates chain to, besides the system's, for an issuer behind a private CA (read when the config is applied); `claims` every token of it must have, such as `repository_owner: acme`; and `requireClaims` every trust rule must pin, such as `[repository]`. None, and nothing can be exchanged |
| `federation.maxLifetimeMinutes` | `60` | The longest an exchanged token lasts, in minutes, up to 720. A rule or the job may ask for less |
| `federation.maxInForce` | `100` | How many exchanged tokens one service account may have in force, up to 1000. Counted apart from `maxPerUser`, so busy pipelines never stop their team making tokens |
| `federation.historyDays` | `7` | How many days an ended exchanged token stays listed, 1 to 366 |
| `notify` | see below | What owners are told through a notifications plugin (see [Notifications](#notifications)) |
| `notify.expiryWarningDays` | `[7, 1]` | Tell owners this many days before a token expires or stops for going unused, up to 5 days from 1 to 366. `[]` turns it off |
| `notify.created` | `true` | Tell a service account's team when someone makes it a token |
| `notify.revoked` | `true` | Tell owners when someone else revokes their token |
| `notify.cliSignIn` | `true` | Tell people when a command-line tool, such as `kigumi auth login`, is signed in as them (see [Signing in from the command line](#signing-in-from-the-command-line)) |
| `notify.leakGroup` | unset | A group also told when a token is reported leaked, such as `group:default/security` |

The key is never put in `kigumi.yml`, which ends up in git, CI logs and support bundles. For production, point `keyFile` at a file only this plugin can read and that is not backed up with the data directory, such as a Kubernetes Secret, a Vault Agent file or a systemd credential:

```yaml
  - name: auth-token
    run: ./kigumi-plugins/auth-token/bin/auth-token
    trustRoot: true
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
| `auth-token.cli-tokens.create` | Authorize command-line sign-ins (`kigumi auth login`), which make a token of yours for the tool. Without it the sign-in pages say to ask an administrator |
| `auth-token.service-account-tokens.create` | Make tokens for the service accounts your groups own. Without it a member still sees, renames and revokes their tokens on **Service account tokens** in Settings, which every signed-in user has, and the page says to ask an administrator |
| `auth-token.tokens.manage` | See every user's tokens, and revoke any of them; make, see and revoke any service account's tokens. **API tokens** under Administration in the user menu opens this page |

Without a `permission.v1` provider, everyone who signs in, except guests, has `auth-token.tokens.create`, `auth-token.cli-tokens.create` and `auth-token.service-account-tokens.create`, and nobody has `auth-token.tokens.manage`. With one, a user has what it grants: permission-rbac's starter set lets everyone make tokens and sign tools in (the `everyone-makes-tokens` binding of its `token-maker` role); bind the role to some groups instead to limit who may.

Signing a tool in is a permission apart from making tokens on the page, so an organisation can forbid personal tokens yet allow `kigumi auth login`. A command-line sign-in's token is tied to a machine (its name and host), the person is told of it, signing in again on that machine replaces it rather than adding one, `cliLogin.maxLifetimeDays` can keep it short, and the person sees and may narrow what it asks for. Move `auth-token.cli-tokens.create` to a role of its own to split them. Taking `auth-token.tokens.create` away leaves existing tokens working; revoke them to end them.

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

- **Scopes** say which plugins a token may call, and whether it may only read (GET and HEAD) or also write. kigumi checks them on the request itself, before any plugin sees it, so they work for every plugin, including ones that check no permissions. On **New token**, **Custom** sets them in the **Plugin** and **Access** table: **Read** is `<plugin>:read`, **Read and write** is `<plugin>:write`, **Core API** is `core` and **Everything else** is `*`. The table lists the plugins you may open that publish an API description (manifest `api.openapi`); a token reaches any other plugin only through **Everything else**. **Read only** is `*:read`.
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

## Signing in from the command line

The plugin provides `cli-login.v1`, so a command-line tool such as `kigumi auth login` signs in as a person without anyone copying a token. The tool asks for a login, you authorize it in your browser, where you are signed in already, and the tool gets an ordinary API token of yours: listed on **API tokens** with its other tokens, with the usual expiry and idle rules, and revocable there like any other. Your sign-in plugin's sign-in, MFA and policies apply as for any page, because authorizing happens on a page.

There are two ways, as OAuth 2.0 has for native apps:

- **This browser** (loopback, RFC 8252). The tool listens on `127.0.0.1` and opens `/tokens/cli?login=<id>` in your browser. Once you authorize, the browser goes back to the tool with a one-time code. Only `http` addresses on `127.0.0.1`, `[::1]` or `localhost` with a port are accepted as where to go back to.
- **Device code** (RFC 8628), for a machine without a browser, such as one you reach over SSH. The tool shows a code like `WDJB-MJHT` and the page `/tokens/device`. Open it on any device, enter the code and authorize; the tool asks every 5 seconds until then.

The page shows who asks before you authorize: the tool and machine (**kigumi CLI on laptop-7**), which way it signs in, the client as the tool's User-Agent names it (`kigumi/1.4.0 (linux/amd64)`, shown as plain text), the address the request came from, marked **same address as you** or **different from your address**, when it started, what the token may do (full access, read only, or each plugin and permission) and how long it lasts. The address is a hint, not a check: a device sign-in over SSH comes from another machine, so its address differs. There is no lookup of where an address is. It warns: authorize only if you just ran the command yourself, since anyone with the token can act as you. **Deny** tells the tool no, and nothing is made.

You may narrow what the tool asked for before you authorize, never widen it, as on an OAuth consent page: untick a plugin, turn a plugin's read and change into read only, untick permissions, or shorten the lifetime. A request for full access shows a red warning and can be narrowed to read only or to plugins you pick, from the same list **New token** offers. The server checks it too: each scope approved must be one asked for or narrower, as kigumi reads scopes (`*` names every plugin, kigumi's own API included, and write includes read), each permission one asked for, and the lifetime no longer than asked. An empty scope list or permission list means no limit, so it is refused in place of a list the tool asked for. The token has what you approved, and the tool is told so.

- **PKCE.** The tool proves the login is its own (RFC 7636, S256): it sends a hash of a secret when it starts and the secret when it takes the token. Seeing the login's id, the code or the redirect is not enough to take the token. A wrong secret or code ends the login.
- **Authorizing is making a token.** It needs `auth-token.cli-tokens.create` (see [Permissions](#permissions)), a recent sign-in (the page sends you to sign in again, and back), and the scopes and permissions asked for must be yours to give, checked as you authorize. A token cannot authorize a login, so a leaked one cannot make more. The token is yours: you own and made it.
- **One token per tool and machine.** Signing the same tool in again on the same machine (the same host name, in any case) ends the token it had before, and the approval page says so first ("This replaces your sign-in on laptop-7 from …"), which the list shows as **Replaced by a new sign-in**, so re-running `kigumi auth login` does not pile up tokens. The new token does not count against `maxPerUser` for the one it replaces.
- **Signing out.** `kigumi auth logout` ends the token it holds, as holding a token is proof enough to end it; the list shows it **Signed out**.
- **Told.** A sign-in tells you on the `cli-sign-in` topic (`notify.cliSignIn`), with the address and client it came from and a link to your tokens, so one you did not make stands out.
- **Limits.** A login waits 10 minutes for its person, then expires; it is given out once, and forgotten when answered. At most 1000 logins wait at a time, and 10 from one address, counting an IPv6 address by its /64 (`429 rate_limited` beyond). A person may enter 10 wrong codes in 10 minutes. The lifetime a tool asks for is at most `cliLogin.maxLifetimeDays`, and the shorter of that and `defaultLifetimeDays` when it asks for none. Logins are kept in memory: a restart drops those waiting, and their tools start again.

The audit log has a line for each login approved or denied, and the token's `API token created` line says `via=cli-login`, the way it signed in (`flow`) and the address it came from (`from`).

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
3. **Make a token.** A member of the owning group opens **Service account tokens** in Settings (user menu), picks the account and makes a token, as with their own: with a recent sign-in, `auth-token.service-account-tokens.create`, and limited, if they like, to what the account holds. Make one token per pipeline: each records who made it, and revoking one stops only that pipeline.

A service account's token:

- **Acts as the account**, with the account's groups as the catalog says now; never as its maker. It does not stop when its maker leaves.
- **Lives while the account does.** kigumi refuses it once the account's entity, or its owner group, is gone from the catalog. An account gone for an hour has its tokens end for good (**Account removed**), so an account made later under the same name never brings them back. No sign-in keeps it alive: it still expires, and stops when unused for `maxIdleDays`.
- **Is the owning team's.** Any member sees, renames and revokes it, with or without the permission to make tokens; nobody else finds it, except those with `auth-token.tokens.manage`.

A service account's catalog page has a **Tokens** card for its owning group's members and administrators: how many tokens are in force, when the next one expires, when one was last used, and a link to manage them. Others do not see it, unless the catalog's `entityPage.empty` is `show`.

**Service account tokens** lists only the accounts your groups own. Administrators find any account's tokens on **API tokens** under Administration: filter by **Service accounts**, pick the account, and revoke one token or all of the account's.

Only one auth plugin may hand over service accounts (manifest `auth.serviceAccounts`); this one does.

## Exchanging CI tokens

A token pasted into a CI system's secrets lasts for weeks and works from anywhere it leaks to. A CI job can do without: its platform signs an ID token saying which repository, branch and environment it runs for, and the job exchanges it here for a service account token that lasts an hour (workload identity federation, as AWS, Google Cloud and Kubernetes offer it; the `token-exchange.v1` contract, after RFC 8693).

Two parties decide, each in a reviewed change:

1. **The operator accepts the platform**, in this plugin's config, locked to the organisation:

   ```yaml
   config:
     federation:
       issuers:
         - issuer: https://token.actions.githubusercontent.com
           name: github
           audience: https://kigumi.example.com
           claims: { repository_owner_id: "1234567" }   # every token must be acme's
           requireClaims: [repository_id]                # every rule must name a repository
   ```

2. **The account's team trusts its pipeline**, in the account's catalog entity:

   ```yaml
   kind: ServiceAccount
   metadata: { name: deploy-bot }
   spec:
     owner: dev
     memberOf: [deployers]
     federation:
       - name: deploy-main
         issuer: https://token.actions.githubusercontent.com
         claims: { repository_id: "987654", ref: refs/heads/main, environment: production }
         maxLifetimeMinutes: 15
         permissions: [workflow.run.start, workflow.run.read]
   ```

   Claims are matched whole, `*` standing for any run of characters (`refs/heads/release-*`), and a list matches any of its values. Every claim must match, and the issuer's own claims too; a rule that does not pin the issuer's `requireClaims` with more than `*` accepts nothing, and is logged. The catalog shows a rule this plugin would not apply as written, such as one for an issuer it does not accept, as a problem on the account (`entity-validator.v1`), and `kigumi catalog validate --server` fails on it, so the team learns in review, not when a pipeline is refused.

3. **The job exchanges its token.** With the kigumi CLI in GitHub Actions (the job needs `permissions: id-token: write`):

   ```sh
   export KIGUMI_API_TOKEN=$(kigumi auth exchange --github-actions --audience https://kigumi.example.com --service-account serviceaccount:default/deploy-bot)
   ```

   Or by hand: `POST /api/_cap/token-exchange.v1/exchange` with `{"subjectToken": "<the ID token>", "serviceAccount": "serviceaccount:default/deploy-bot"}`, no credential needed.

### In production

The issuer is the CI platform itself; nothing runs beside kigumi (the demo's `ciissuer` stands in for one, and never belongs in a deployment). kigumi needs to reach the issuer's discovery document and keys over HTTPS; behind a private CA, give its `caFile`.

| Platform | `issuer` | The job's token |
|---|---|---|
| GitHub Actions | `https://token.actions.githubusercontent.com` | `permissions: id-token: write`; `kigumi auth exchange --github-actions --audience <url>` |
| GitHub Enterprise Server | `https://<host>/_services/token` | the same |
| GitLab, SaaS or self-managed | `https://gitlab.com`, or the instance's URL | `id_tokens: { KIGUMI_ID_TOKEN: { aud: <url> } }`; `--token-env KIGUMI_ID_TOKEN` |
| CircleCI | `https://oidc.circleci.com/org/<organization id>` | `--token-env CIRCLE_OIDC_TOKEN_V2` (its audience is the organization id: set `audience` to it) |
| Buildkite | `https://agent.buildkite.com` | `buildkite-agent oidc request-token --audience <url>` into a file; `--token-file` |
| Bitbucket Pipelines | `https://api.bitbucket.org/2.0/workspaces/<workspace>/pipelines-config/identity/oidc` | `oidc: true` on the step; `--token-env BITBUCKET_STEP_OIDC_TOKEN` |
| Kubernetes (Argo Workflows, Tekton, any pod) | the cluster's service account issuer (`kubectl get --raw /.well-known/openid-configuration`) | a projected service account token with `audience: <url>`; `--token-file` |

Pin what cannot be taken over:

- **Ids, not names.** A name is freed when an organisation, group or repository is renamed or deleted, and whoever registers it next gets its tokens. Lock the issuer to the organisation's id and make rules pin repositories by id: GitHub's `repository_owner_id` and `repository_id`, GitLab's `namespace_id` and `project_id`. The names (`repository`, `project_path`) are fine to add for reading, never alone.
- **A protected path to production.** Branch and tag claims say what was pushed, not that anyone approved it. Pin a claim the platform only grants after a review: GitHub's `environment` (an environment with required reviewers and its own branch rules), GitLab's `ref_protected: "true"` with `environment`. A pull request's job then cannot get the production account's token.
- **One audience, kigumi's.** Jobs ask their platform for a token for kigumi's URL, so a token meant for a cloud provider or Vault is refused here, and one meant for kigumi is refused there.
- **Short and narrow.** `maxLifetimeMinutes` as long as the job, `scopes` and `permissions` to what it calls; one service account for each environment, so a rule never spans development and production.

GitLab, self-managed behind the company CA:

```yaml
issuers:
  - issuer: https://gitlab.acme.internal
    name: gitlab
    audience: https://kigumi.acme.internal
    caFile: /etc/kigumi/ca/acme-root.pem
    claims: { namespace_id: "42" }
    requireClaims: [project_id]
```

```yaml
federation:
  - name: release
    issuer: https://gitlab.acme.internal
    claims: { project_id: "1337", ref_protected: "true", environment: production }
```

Kubernetes: the API server is the issuer. Let kigumi read its discovery document and keys without a credential, which the cluster grants with one binding (`kubectl create clusterrolebinding oidc-discovery --clusterrole=system:service-account-issuer-discovery --group=system:unauthenticated`), and give the cluster's CA (`caFile: /var/run/secrets/kubernetes.io/serviceaccount/ca.crt` when kigumi runs in it). Managed clusters (EKS, GKE, AKS) publish them on a public URL instead. A rule pins the pod's service account, its `sub`:

```yaml
federation:
  - name: argo-deploy
    issuer: https://kubernetes.default.svc.cluster.local
    claims: { sub: "system:serviceaccount:ci:deployer" }
```

and the pod mounts a token for kigumi:

```yaml
volumes:
  - name: kigumi-token
    projected:
      sources:
        - serviceAccountToken: { audience: https://kigumi.acme.internal, path: token, expirationSeconds: 600 }
```

What the plugin checks: the token is signed with a key the issuer publishes (`RS*`, `PS*` or `ES*`; never a shared secret), names the configured audience, has not expired, ends within a day and was not issued in the future (a minute's leeway), carries the issuer's claims, and was not exchanged before (by its `jti`). Then the account must exist and one of its rules accept it. The token it gives lasts the shortest of `federation.maxLifetimeMinutes`, the rule's `maxLifetimeMinutes` and what the job asks for, with the rule's `scopes` and `permissions` (the job may ask for fewer) checked as any token's against what the account holds.

A refused job is told only `400 invalid_grant`, so nobody probes the rules; why is in the log line `token exchange refused` (`result`, `detail`, `issuer`, `account`, `subject`) and the `auth_token_exchanges_total` metric. A fault here or at the issuer is `503`: the issuer's keys are cached for an hour and kept while it is down, so only an issuer never reached refuses.

An exchanged token is an ordinary token of the account, revocable and refused once the account is gone, but kept apart from the tokens people make, since a busy pipeline makes one each run. The account's page lists the tokens people made, and under **CI jobs** its trust rules as the catalog has them: what each accepts, the problem when it accepts nothing as written, its tokens in force and kept, and the latest job (repository and branch or tag); each rule's tokens on request, with the claims they came from. When a pipeline is compromised, **Revoke** ends one rule's tokens in force, or **Revoke all** every CI token of the account (`DELETE /tokens?user=<account>&origin=exchanged[&rule=<rule>]`); to stop new ones, change the rule in the catalog. The page of every user's tokens shows people's tokens unless its filter asks for CI jobs' (`origin=exchanged`) or both, and the leaked-token finder finds either. A rule removed from the catalog still shows while its tokens are kept (`federation.historyDays`). An exchanged token is not told to the team (`notify.created`) and gets no expiry warnings, being one of hundreds. Remembering exchanged tokens is in memory: after a restart, a platform token already exchanged could be exchanged again until it expires, minutes for the platforms this is for.

## Notifications

With a notifications plugin installed (one that provides `notify.v1`), the plugin tells people about their tokens. A person's tokens are told to them; a service account's to the team that owns it, through the hub's routing (inbox, email, webhook). What you do to your own tokens tells you nothing.

| Topic | When | Severity | Can be turned off |
|---|---|---|---|
| `token-created` | Someone made a token for a service account your team owns | info | `notify.created`, or muted by people |
| `token-expiring` | A token expires, or stops for going unused, within one of `notify.expiryWarningDays`; the later warning replaces the earlier | warning | `notify.expiryWarningDays: []`, or muted by people |
| `token-revoked` | An administrator or a teammate revoked it, one at a time or all of an owner's | warning | `notify.revoked`, or muted by people |
| `token-leaked` | It was reported leaked, by whoever held it or by a user, and revoked; `notify.leakGroup` is told too | danger | No: required |
| `cli-sign-in` | A command-line tool was signed in as you and got a token, with the address it asked from | info | `notify.cliSignIn`, or muted by people |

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

## Audit events

The plugin records what it does in core's audit trail (see core's `docs/audit-events.md`). A token is recorded before it is handed over. When the trail cannot take the event, the token ends at once and the request is answered 503 `audit_unavailable`: no credential leaves unrecorded. A token ending is recorded without waiting, and never refused.

From the contracts it provides:

| Type | When |
|---|---|
| `cli-login.token.issue` | A command-line tool collects its token after its person approved the sign-in; denied when the code or verifier is wrong |
| `cli-login.token.revoke` | A tool signs out |
| `token-exchange.token.exchange` | A CI job exchanges its platform's token for a service account's, or is refused; the actor is the account, with the platform's issuer and subject |

Its own, named after the plugin (`auth-token` here):

| Type | When |
|---|---|
| `auth-token.token.create` | Someone makes a token on the API tokens pages, or is refused |
| `auth-token.token.end` | A token ends early: revoked, reported leaked, unused, its account removed, replaced by signing the same tool in again, or signed out |
| `auth-token.token.rename` | A token is renamed |
| `auth-token.token.lookup` | Someone looks up which token a value is |
| `auth-token.login.answer` | A person approves or denies a command-line sign-in, or may not |

Events carry token ids and owners, never token values.

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="auth-token"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `auth_token_authentications_total` | counter | `result` (`success`, `ended`, `unknown`, `none`) | Requests core asked about: `ended` is a token of this plugin's that has ended, still in use somewhere, such as a pipeline after a revoke; `unknown` one of its form (checksum and all) it never made or no longer keeps; `none` no Bearer token of its form, such as another auth plugin's |
| `auth_token_tokens_created_total` | counter | `owner` (`user`, `service_account`) | Tokens people made, by command-line sign-in too; exchanged tokens are counted by `auth_token_exchanges_total{result="ok"}` |
| `auth_token_tokens_ended_total` | counter | `reason` (`revoked`, `leaked`, `unused`, `removed`, `replaced`, `signed-out`) | Tokens ended by something that happened; one that expires is not counted, and shows as one fewer in force |
| `auth_token_tokens_active` | gauge | `owner` | Tokens people made in force now, kept up as they are made and ended and at each sweep of unused and expired ones; exchanged tokens are counted apart |
| `auth_token_exchanged_tokens_active` | gauge | `issuer` (`federation.issuers` name) | Exchanged tokens in force now, kept apart since a busy pipeline makes one each run; an account's own count against `federation.maxInForce` is on its page, and `too_many` exchanges say one reached it |
| `auth_token_exchanges_total` | counter | `issuer` (`federation.issuers` name, `unknown` for a token of none), `result` (`ok`, `invalid_token`, `untrusted_issuer`, `issuer_claims`, `replay`, `no_rule`, `no_account`, `too_many`, `unavailable`, `bad_request`) | Token exchanges by CI jobs (see [Exchanging CI tokens](#exchanging-ci-tokens)); `replay` or `issuer_claims` page (`KigumiTokenExchangeAbuse`), which a job never causes by mistake, and `unavailable` lasting opens a ticket (`KigumiTokenIssuerUnavailable`) |

## Security

- Protect the data directory. `tokens.json` holds token hashes, owners and dates. The tokens themselves are not stored, so a copy of the file cannot be used to call the API. Keep the key in a different place from the file, so one leak does not expose both.
- Tokens are 190 random bits, so a keyed fast hash is enough. Slow password hashes such as bcrypt protect guessable secrets and add nothing here.
- A token is shown in the browser once, and its page is never cached.
- Making and revoking tokens works only from kigumi's own pages, checked by `Sec-Fetch-Site` or `Origin`, or from outside a browser.
- The plugin logs every token made, renamed, revoked, replaced and ended unused, and every command-line sign-in approved or denied, with `audit=true`, the token's id and name (old and new for a rename), its owner and who acted. It never logs the token itself.
- An ended token keeps its hash, so a leak report can say it ended, but never works again. Where it was last used from is forgotten when it ends.
- Last use is recorded to the minute and saved every minute, with the address and User-Agent it came from, as core saw them. The list shows them, so an owner can spot a token used from somewhere unexpected. Behind a proxy, list it in core's `server.trustedProxies`, or the address is the proxy's. The address is personal data; it is kept only for the last use and goes when the token does.
- The device flow can be phished: anyone can start a device login and send you its code, or a link with the code filled in, asking you to authorize it, and the token then goes to their machine. The approval page shows the address the login came from, marked when it differs from yours, the client and a warning, and you are told of each sign-in, but a person in a hurry may still authorize. The browser (loopback) flow does not have this risk in the same way, since its token goes only to a tool listening on your own machine. If your people never sign in from machines without a browser, set `cliLogin.device: false`.
- kigumi rate-limits each token on its own (core's `server.rateLimit.user`), apart from its owner's browser, so a runaway script gets `429 rate_limited` without locking its owner out.
- For CI, give each pipeline its own named token with a short lifetime. Make it read only when it only reads.
- kigumi checks a token's scopes on the request the token makes. When the plugin it calls then calls another plugin itself, that call is the plugin's, not the token's, and the token's scopes do not apply to it; its permission list still does, in every permission check made for the token's owner. So a token limited to one plugin can still cause what that plugin does with other plugins on its behalf.
