# catalog-source-signins

Adds the people who sign in to kigumi to the [catalog](../catalog/README.md), with a `Group` for each of their groups. They then show in the catalog, the user picker and owner fields, and nobody has to write their entities first.

Use it when people sign in through an identity provider, such as Google, Entra ID or a partner's directory, and your catalog doesn't list them all. That is with `auth.users: auth`, or with `auth.users: catalog` and `auth.unknownUsers: claims`.

It lists only people who have signed in, not everyone in the directory. Without it they can still sign in, with the groups their provider gives them, but the catalog doesn't have them.

## Quick start

```yaml
plugins:
  - name: catalog
    run: ./kigumi-plugins/catalog/bin/catalog
    trustRoot: true
  - name: catalog-source-fs        # your own entities, which win
    run: ./kigumi-plugins/catalog-source-fs/bin/catalog-source-fs
    config:
      path: /srv/catalog
  - name: catalog-source-signins
    run: ./kigumi-plugins/catalog-source-signins/bin/catalog-source-signins
    config:
      expireAfter: 720h
      providers: [auth-google]      # only users who sign in with Google
```

## What it adds

For each person, a `User` as core took them:

- their name, with any identity prefix, such as `partner.dave`;
- their groups, with mapped `idpGroups`;
- their display name, email and time zone (`zoneinfo` at the provider).

Someone who signs in through several plugins is one `User`. They have the groups from all of them, and the profile from the latest sign-in. Each plugin adds its own annotations:

| Annotation | Holds |
|---|---|
| `kigumi/synced-at.<plugin>` | When they last signed in through it. |
| `kigumi/idp-subject.<plugin>` | The provider's own id of the account, if the plugin gives it. |

**How long they stay.** A person is listed for each plugin until `expireAfter` after their last sign-in through it. They go when no plugin is left. A group goes with its last listed member.

## It never changes who can sign in

- **Your own entities win.** One of the same name from any other source comes first, without a problem. This plugin never changes it.
- **Core ignores the users it lists.** They let nobody in, and give nobody groups. If you remove someone's own entity, this one doesn't keep them in. With `auth.unknownUsers: deny`, it changes nothing about who can sign in.

Its entities have the annotation `kigumi/managed-by: signin` and the precedence `observed` ([the same entity twice](../catalog/docs/reference.md#the-same-entity-twice)).

## Which sign-ins it sees

Core tells it of each sign-in, and of each check that confirms a session ([`signin-observer.v1`](../../kigumi/spec/capabilities/signin-observer.v1/openapi.yml)).

- **Only sessions core keeps** (`auth.sessions: core`) count. API tokens and other credentials checked on each request don't.
- **A sign-in while the plugin is down is missed,** since core doesn't retry. The person appears at their next sign-in or session check.
- **Only core can tell it.** Any other caller gets `403`.

## What it stores

`signins.json` in its data directory, with mode 0600. You can lose it: people come back as they sign in again. A file that can't be read is moved to `signins.json.corrupt`, and the plugin starts empty.

## Configuration

| Key | Default | Description |
|---|---|---|
| `expireAfter` | `720h` | How long after their last sign-in through an auth plugin a user stays listed for it, as a Go duration of at least `1h` |
| `providers` | `[]` | The auth plugins, by name in `kigumi.yml`, whose sign-ins are listed. Empty for all. Leave out a plugin whose users the catalog lists already |

## Development

```sh
make build
make test
```
