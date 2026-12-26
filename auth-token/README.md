# auth-token

API tokens for [kigumi](https://kigumi.sadman.xyz/kigumi). People and teams make tokens for scripts, tools and pipelines, which then call kigumi's API.

A token acts as its owner, a person or a [service account](docs/service-accounts.md). It can do what its owner can do now, or less, never more.

| You want to | Read |
|---|---|
| Set the plugin up | This page |
| Limit a token, or see why one is refused | [What a token can do](docs/access.md) |
| Sign in with `kigumi auth login` | [Signing in from the command line](docs/command-line.md) |
| Give a pipeline access | [Service accounts](docs/service-accounts.md) |
| Let CI jobs in without a stored secret | [Exchanging CI tokens](docs/ci-tokens.md) |
| Revoke a leaked token, or scan for them | [When a token leaks](docs/leaks.md) |

## Quick start

```yaml
plugins:
  - name: auth-token
    run: ./kigumi-plugins/auth-token/bin/auth-token
    trustRoot: true
```

Install it next to your sign-in plugins (`auth-oidc`, `auth-basic`). It isn't a way to sign in: it only recognises requests that carry its tokens.

Then open **API tokens** in Settings (user menu), choose **New token** and copy it:

```sh
curl -H "Authorization: Bearer kgm_..." https://kigumi.example.com/_kigumi/me
curl -H "Authorization: Bearer kgm_..." https://kigumi.example.com/api/_cap/catalog.v1/entities
```

A token is shown only once. A request with an expired, revoked or mistyped token gets `401`, never guest access.

## Managing tokens

You can give a token a name, rename it and revoke it. The list shows when each was made, when it expires, and when and from where it was last used.

| Page | What it shows |
|---|---|
| `/tokens/` | Your tokens. |
| `/tokens/accounts` | The tokens of the service accounts your groups own. |
| `/tokens/all` | Everyone's, for administrators. |

The pages use the plugin's API, documented at `/api/tokens/openapi.yml`.

### When a token stops

Every token expires. It also stops when it goes unused for `maxIdleDays`, or its owner is [no longer around](docs/access.md#groups-and-leavers).

A token that ended stays listed under **Ended** for `historyDays`, with when, why and who revoked it. Then it is deleted.

### When someone leaves

Their tokens stop on their own, but [how soon depends on your setup](docs/access.md#groups-and-leavers). To cut someone off now, choose **Revoke all API tokens** in the ⋮ menu of their catalog page, or on **API tokens** under Administration. Or call this from your offboarding process:

```http
DELETE /api/tokens/tokens?user=<ref>
```

The caller needs `auth-token.tokens.manage`, and can't use an API token for this. A script can sign in with an [auth-basic](../auth-basic/README.md) account instead.

### The Tokens card

The catalog page of a person or service account has a **Tokens** card. It shows how many tokens are in force, when the next one expires and when one was last used. For a person, it also shows whether their tokens are paused until they sign in.

The person or the account's owning group sees it, and administrators. Others see it only when the catalog's `entityPage.empty` is `show`.

## Permissions

| Permission | Lets a user |
|---|---|
| `auth-token.tokens.create` | Make tokens of their own. |
| `auth-token.cli-tokens.create` | Authorize [command-line sign-ins](docs/command-line.md), which make a token of theirs for the tool. |
| `auth-token.service-account-tokens.create` | Make tokens for the service accounts their groups own. |
| `auth-token.tokens.manage` | See and revoke every token, and make tokens for any service account. |

Without a permission to make tokens, people still see, rename and revoke the ones they have. The page tells them to ask an administrator for new ones. Taking a permission away leaves existing tokens working, so revoke those you want to end.

**With no `permission.v1` provider,** everyone signed in except guests has the three `create` permissions, and nobody has `auth-token.tokens.manage`.

**With permission-rbac,** its starter set lets everyone make tokens and sign tools in: the binding `everyone-makes-tokens` of the role `token-maker`. Bind the role to some groups instead to limit who can.

You can forbid personal tokens and still allow `kigumi auth login`. Put `auth-token.cli-tokens.create` in a role of its own. A sign-in's token is safer than one made by hand: it is tied to a machine, replaced at the next sign-in, and can be kept short with `cliLogin.maxLifetimeDays`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `maxLifetimeDays` | `90` | The longest a token can last, in days, up to 366. |
| `defaultLifetimeDays` | `30` | How long a new token lasts unless its maker picks otherwise. At most `maxLifetimeDays`. |
| `maxPerUser` | `20` | How many tokens in force one person or service account can have, up to 100. |
| `maxIdleDays` | `45` | A token unused for this many days stops for good, up to 366. `0` turns it off. |
| `historyDays` | `90` | How many days an ended token stays listed, 1 to 366. The audit log keeps the full record. |
| `keyFile` | unset | File with the [secret key](#the-token-key) tokens are hashed with. |
| `previousKeyFiles` | `[]` | Other keys to accept, while you [rotate](#rotating-the-key). |

`maxIdleDays` counts from when the token was made if it was never used. The default follows the CIS control on dormant credentials. Raise it for jobs that run less often.

### `cliLogin`

How command-line tools [sign in](docs/command-line.md).

| Key | Default | Description |
|---|---|---|
| `cliLogin.maxLifetimeDays` | `maxLifetimeDays` | The longest a tool's token can last, in days. At most `maxLifetimeDays`. |
| `cliLogin.device` | `true` | Allow the [device flow](docs/command-line.md#two-ways-to-sign-in), for machines without a browser. `false` leaves only the browser flow. |

### `federation`

Which platforms' tokens CI jobs can [exchange](docs/ci-tokens.md) for service account tokens.

| Key | Default | Description |
|---|---|---|
| `federation.issuers` | `[]` | The [platforms accepted](docs/ci-tokens.md#1-accept-the-platform), up to 16. With none, nothing can be exchanged. |
| `federation.maxLifetimeMinutes` | `60` | The longest an exchanged token lasts, in minutes, up to 720. |
| `federation.maxInForce` | `100` | How many exchanged tokens one service account can have in force, up to 1000. |
| `federation.historyDays` | `7` | How many days an ended exchanged token stays listed, 1 to 366. |

Exchanged tokens don't count against `maxPerUser`. So a busy pipeline never stops its team making tokens.

### `notify`

What owners are [told](#notifications).

| Key | Default | Description |
|---|---|---|
| `notify.expiryWarningDays` | `[7, 1]` | Warn this many days before a token stops. Up to 5 values from 1 to 366. `[]` turns it off. |
| `notify.created` | `true` | Tell a service account's team when someone makes it a token. |
| `notify.revoked` | `true` | Tell owners when someone else revokes their token. |
| `notify.cliSignIn` | `true` | Tell people when a command-line tool is signed in as them. |
| `notify.leakGroup` | unset | A group also told when a token is reported leaked, such as `group:default/security`. |

## The token key

The plugin stores only a keyed hash (HMAC-SHA256) of each token. Without the key, the database can't even confirm that a token found elsewhere is real.

With no `keyFile`, the plugin makes `token.key` in its data directory on first start. For production, keep the key apart from the data directory and its backups. Use a file only this plugin can read, such as a Kubernetes Secret, a Vault Agent file or a systemd credential:

```yaml
  - name: auth-token
    run: ./kigumi-plugins/auth-token/bin/auth-token
    trustRoot: true
    config:
      keyFile: /run/secrets/kigumi-token-key
```

The file needs at least 32 bytes, such as the output of `openssl rand -hex 32`. The key itself never goes in `kigumi.yml`, which ends up in git, CI logs and support bundles.

### Several replicas

Replicas of the plugin that share a PostgreSQL database need the same key, so set `keyFile`. Without it, each replica makes a key of its own.

A replica whose key the running ones don't have is not ready, and answers `503` for every token. `kigumi plugins status auth-token` shows its condition `KeyShared` as false. The other replicas go on. Give it the right file, and it starts to serve.

### Rotating the key

With one replica:

1. Write a new key file, and list the old one under `previousKeyFiles`:

   ```yaml
   config:
     keyFile: /run/secrets/kigumi-token-key-2026
     previousKeyFiles: [/run/secrets/kigumi-token-key-2025]
   ```

2. Wait until `maxLifetimeDays` has passed. Each token moves to the new key the first time it is used, so by then every token in force has moved or expired.
3. Remove the old key from `previousKeyFiles` and delete it.

With several replicas, each must know the new key before any of them uses it:

1. Add the new key to `previousKeyFiles` on every replica. `keyFile` stays the old one.
2. Once all replicas have it, make the new key `keyFile` and list the old one in `previousKeyFiles`. You can do this one replica at a time.
3. Wait and remove the old key, as above.

A token stops working when the key it was made under is gone. `kigumi plugins status auth-token` then shows `TokenKeys` with how many tokens that affects.

## Notifications

With a plugin that provides `notify.v1` installed, people hear about their tokens. A service account's tokens are told to the team that owns it. Without one, nothing is sent and nothing fails.

| Topic | When | Severity | Turn it off with |
|---|---|---|---|
| `token-created` | Someone made a token for a service account your team owns. | info | `notify.created` |
| `token-expiring` | A token expires, or stops for going unused, within one of the warning days. | warning | `notify.expiryWarningDays: []` |
| `token-revoked` | An administrator or a teammate revoked one or all of the owner's tokens. | warning | `notify.revoked` |
| `token-leaked` | A token was reported leaked, and revoked. | danger | Can't be turned off |
| `cli-sign-in` | A command-line tool got a token as you. Names the address it asked from. | info | `notify.cliSignIn` |

- People can mute every topic but `token-leaked` for themselves.
- Making, revoking or reporting your own token doesn't notify you. `notify.leakGroup` still hears of a leak you report yourself.
- A later expiry warning replaces the earlier one. The plugin checks a minute after it starts, then every 15 minutes.
- [Exchanged tokens](docs/ci-tokens.md) get no `token-created` or `token-expiring`, as a pipeline makes hundreds.

## Audit events

The plugin records these in [kigumi's audit trail](../../kigumi/docs/audit-events.md). They carry token ids and owners, never token values.

**No token leaves unrecorded.** If the trail can't take the event for a new token, the token ends at once and the answer is `503 audit_unavailable`. Ending a token is never refused: that event is recorded afterwards.

| Type | When |
|---|---|
| `auth-token.token.create` | Someone makes a token on the API tokens pages, or is refused. |
| `auth-token.token.end` | A token ends early, for any `reason` but expiry. |
| `auth-token.token.rename` | A token is renamed. |
| `auth-token.token.lookup` | Someone looks up which token a value is. |
| `auth-token.login.answer` | A person approves or denies a command-line sign-in, or isn't allowed to. |
| `cli-login.token.issue` | A command-line tool collects its token. Denied when the code or verifier is wrong. |
| `cli-login.token.revoke` | A tool signs out. |
| `token-exchange.token.exchange` | A CI job exchanges its platform's token, or is refused. The actor is the account, with the platform's issuer and subject. |

Types that start with `auth-token` follow the plugin's name in `kigumi.yml`. The last three come from the contracts it provides.

## Metrics

kigumi adds these to `/_kigumi/metrics` with `plugin="auth-token"`, along with [the SDK's metrics](../sdk/README.md#the-sdks-metrics).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `auth_token_authentications_total` | counter | `result` (`success`, `ended`, `unknown`, `none`, `unavailable`) | Requests kigumi asked the plugin about. |
| `auth_token_tokens_created_total` | counter | `owner` (`user`, `service_account`) | Tokens people made, command-line sign-ins included. |
| `auth_token_tokens_ended_total` | counter | `reason` (`revoked`, `leaked`, `unused`, `removed`, `replaced`, `signed-out`) | Tokens that ended early. An expiry isn't counted. |
| `auth_token_tokens_active` | gauge | `owner` | Tokens people made that are in force now. |
| `auth_token_exchanged_tokens_active` | gauge | `issuer` (`federation.issuers` name) | Exchanged tokens in force now. |
| `auth_token_exchanges_total` | counter | `issuer` (`federation.issuers` name, `unknown` for a token of none), `result` (`ok`, `invalid_token`, `untrusted_issuer`, `issuer_claims`, `replay`, `no_rule`, `no_account`, `too_many`, `unavailable`, `bad_request`) | [Token exchanges](docs/ci-tokens.md#when-a-job-is-refused) by CI jobs. |

What each `result` of `auth_token_authentications_total` means:

- **`ended`:** a token that has ended is still in use somewhere, such as in a pipeline after a revoke.
- **`unknown`:** it looks like a token, checksum and all, but the plugin never made it or no longer keeps it.
- **`none`:** no token of this kind, such as another sign-in plugin's credential.
- **`unavailable`:** the database is away, so the token can't be checked. kigumi refuses the request with `503`.

Exchanged tokens have their own two `exchange` metrics. `auth_token_tokens_ended_total` also counts those that end early. Two alerts watch `auth_token_exchanges_total`:

- **`KigumiTokenExchangeAbuse`** pages on `replay` or `issuer_claims`, which a job never causes by mistake.
- **`KigumiTokenIssuerUnavailable`** opens a ticket when `unavailable` lasts.

## Security

- **Protect the plugin's records.** They hold token hashes, owners and dates, in `store.db` in the data directory or in [PostgreSQL](../../kigumi/docs/configuration/database.md). Nobody can call the API with a replica of it. Keep the [key](#the-token-key) somewhere else, so one leak doesn't expose both.
- **Tokens can't make tokens.** Only someone who signed in some other way can make or revoke them on these pages. So a leaked token can't outlast its own expiry.
- **Making a token needs a recent sign-in.** A stolen browser session can't become a lasting credential.
- **Requests from other sites are refused.** Making and revoking work only from kigumi's own pages, or from outside a browser. The plugin checks `Sec-Fetch-Site` or `Origin`. The endpoint for [reporting a leaked token](docs/leaks.md) has no such check.
- **Token pages are never cached.**
- **Each token has its own rate limit** (`server.rateLimit.user`), apart from its owner's browser. A runaway script gets `429 rate_limited` without locking its owner out.
- **Turn the device flow off if nobody needs it.** It [can be phished](docs/command-line.md#phishing).

**Why a fast hash?** Tokens are 190 random bits. Slow hashes such as bcrypt protect secrets people can guess, and add nothing here.

### Where a token was used

The plugin keeps only a token's last use: the minute, the address and the User-Agent. Owners see them in the list, so they can spot use from somewhere unexpected.

The address is personal data. It is forgotten when the token ends. Behind a proxy, list the proxy in kigumi's `server.trustedProxies`, or every address is the proxy's.

### Logs

The plugin logs every token made, renamed, looked up, revoked, replaced or ended unused, and every command-line sign-in approved or denied. These lines have `audit=true`. Those about a token have its id, its owner and who acted, and a rename has both names. The token itself is never logged.

## Development

```sh
make build
make test
```
