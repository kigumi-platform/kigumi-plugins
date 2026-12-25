# What a token can do

A token can do what its owner can do now, within its scopes and its permission list. Both only take away: they never give a token more than its owner has.

## Limit a token

On **New token**, pick one of these:

| Choice | The token can |
|---|---|
| Full access | Do all you can. |
| **Read only** | Read everything you can read. Good for dashboards and reports. |
| **Custom** | Read or change only the plugins you pick, and use only the permissions you pick. Good for CI jobs. |

You can't change the limits later. Make a new token instead.

### Scopes or permissions?

**Scopes** choose the plugins a token can call, and whether it can only read or also change things. They work for every plugin, because kigumi checks them before the plugin sees the request.

| In the **Custom** table | Scope |
|---|---|
| A plugin, **Read** | `<plugin>:read` |
| A plugin, **Read and write** | `<plugin>:write`, which includes read |
| **Core API** | `core:read` or `core:write`, for kigumi's own API |
| **Everything else** | `*:read` or `*:write`, for every plugin and kigumi's own API |

The table lists the plugins you can open that publish an API description. For any other plugin, use **Everything else**. **Read only** is `*:read`.

**Permissions** choose the actions a token can take inside those plugins, such as `workflow.run.start`. They work only where a plugin checks that permission, and need a `permission.v1` provider.

Start with scopes. Add permissions when read or write is too coarse, such as for a CI token that can start workflow runs but never stop or delete them.

**A permission list must name every permission the token needs,** the reads included. To run a workflow for an entity, a token also needs `catalog.entity.read` to find it.

### What you can choose

- **Scopes:** any plugin kigumi runs, `core` or `*`.
- **Permissions:** those other plugins declare that you hold, and those that apply to resources. If you hold a permission for some resources only, the token can use it only there.
- **Never:** a permission you don't hold, `plugin.access`, or this plugin's own permissions. The answer is `400`.
- **At most** 50 scopes and 50 permissions.

Limiting a token needs no permission beyond `auth-token.tokens.create`.

`plugin.access` is the permission to open a plugin. For a token, scopes decide which plugins it can call, so it is never on a list. You must still hold it yourself: a scope never opens a plugin you can't open.

## Making one needs a recent sign-in

You must have signed in within `auth.sessions.recentSignIn`, 15 minutes by default. Otherwise the page asks you to confirm it's you, then brings you back. The API answers `403 recent_sign_in_required`.

An administrator who looks up someone else's token needs a recent sign-in too. A request made with an API token never counts as recent.

## How a request is checked

kigumi checks each request in this order. The first check that fails answers.

| Check | If it fails |
|---|---|
| 1. The token is in force: known, and not revoked, leaked, expired or unused too long. | `401 unauthenticated` |
| 2. The owner is [still active](#groups-and-leavers). | `401 reauthentication_required` |
| 3. The token is within its own rate limit, `server.rateLimit.user`. | `429 rate_limited` |
| 4. The token's scopes cover the request. | `403 insufficient_scope` |
| 5. The owner has the permission. | The plugin's own refusal, as in the browser |
| 6. The permission is on the token's list, if it has one. | The same |

**Scopes (4).** GET and HEAD need `read`. So do operations kigumi's contracts mark as only reading, such as `POST /api/_cap/catalog.v1/check`. Anything else needs `write`. `/_kigumi/me` and the navigation always answer, so tools can tell who they are. A full-access token has no scopes and skips this check.

**The owner's permissions (5).** Every permission check runs as the owner, opening a plugin included. When the owner loses a permission, their tokens lose it on the next request.

**The list (6).** kigumi denies any permission not on it, in its own checks and in every plugin's, with the reason `credential-permissions`. A permission on the list also covers what it implies, such as a `manage` that implies `read`. `plugin.access` is exempt. If kigumi can't read the permission plugin's answer, it refuses with `502` rather than pass on an answer it couldn't narrow.

### When a plugin calls another plugin

Scopes cover the request the token makes, not what the plugin then does. If that plugin calls another one, the call is the plugin's own, and the token's scopes don't apply to it. So a token limited to one plugin can still cause what that plugin does elsewhere for it.

The permission list does still apply, in every permission check made for the token's owner.

## Groups and leavers

A token has its owner's groups as they are now, not as they were when it was made. Where kigumi gets them depends on `auth.users` in `kigumi.yml`:

| `auth.users` | Groups come from | A change reaches tokens |
|---|---|---|
| `catalog` (recommended) | The catalog. | Within 30 seconds. |
| `auth` | The owner's latest signed-in request, or their sign-in plugin. | Within the hour, if the plugin can look people up, as auth-basic can. |

Removing the person from the catalog, or from such a sign-in plugin, stops their tokens just as fast. The hour is `auth.credentials.ownerRefresh`.

Two setups are slower:

- **`auth.unknownUsers: claims`.** Removing someone from the catalog doesn't stop their tokens, as people without an entry are let in. Remove them from the sign-in plugin too, or revoke their tokens.
- **A sign-in plugin that can't look people up,** such as auth-oidc without `lookup`. With `auth.users: auth`, a change reaches tokens only when the owner next uses kigumi signed in. If they left, their tokens go on for up to the 30 days below.

Either way, a token stops when its owner was neither seen signed in nor confirmed by their sign-in plugin for 30 days (`auth.credentials.ownerMaxIdle`). It then answers `401 reauthentication_required`. So the tokens of someone who leaves stop without anyone revoking them.

A new token works only once its owner has signed in since kigumi started keeping track.

This is about people. [Service accounts](service-accounts.md) never sign in: their catalog entity keeps their tokens going.
