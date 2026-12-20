# catalog-source-signins

Lists the users who sign in to kigumi in the [catalog](../catalog/README.md), with a `Group` for each of their groups. Users then show in the catalog, the user picker and owner fields without anyone writing their entity first.

Use it when people sign in through an identity provider, such as Google, Entra ID or a partner's directory, and your catalog does not list them all: with `auth.users: auth`, or `auth.users: catalog` with `auth.unknownUsers: claims`. Without it those users still sign in, with the groups their provider gives them, but the catalog does not know them. Until a directory sync lists everyone, this lists everyone who has signed in.

## What it does and does not do

- Core tells it of each sign-in to a session core keeps, and of each session check that confirms one ([signin-observer.v1](../../kigumi/spec/capabilities/signin-observer.v1/openapi.yml)). It lists the user as core took them: the name with any identity prefix (`partner.dave`), groups (mapped `idpGroups` included), display name, email and time zone (`spec.profile.timezone`, from the provider's `zoneinfo` claim).
- A user who signs in through several auth plugins is one `User`. Each plugin's annotations are added side by side, never in place of another's: `kigumi/synced-at.<plugin>` (when the user last signed in through it) and `kigumi/idp-subject.<plugin>` (the provider's own id of the account, when the auth plugin hands it over). `memberOf` has the groups from every plugin; the profile is from the latest sign-in.
- Every entity it lists carries `kigumi/managed-by: signin` and the catalog-source.v1 precedence `observed`, so:
  - an entity of the same name from any other source, such as your files, wins, quietly; this plugin never changes curated entities;
  - core takes such a `User` as no User entity: it never lets anyone in, never gives anyone groups, and never keeps in a user whose own entity you removed. With `auth.unknownUsers: deny` it changes nothing about who may sign in.
- A user is listed for each auth plugin until `expireAfter` after their last sign-in through it, then dropped; once no plugin's sign-in is left, so is the user. A group is listed while a listed user is in it.
- Only core may tell it of sign-ins: a call from anyone else (any other `X-Kigumi-Caller`) is refused with `403`.
- Core tells it in the background and does not retry: a sign-in while the plugin is down is missed, and the user appears at their next sign-in or session check.
- API tokens and other credentials checked on each request are not sign-ins: only sign-ins to sessions core keeps (`auth.sessions: core`) are listed.

What it keeps is in `signins.json` in its data directory (mode 0600). It is a cache: if it is lost, users come back as they sign in again. A file that cannot be read is moved to `signins.json.corrupt` and the plugin starts empty.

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

## Configuration

| Key | Default | Description |
|---|---|---|
| `expireAfter` | `720h` | How long after their last sign-in through an auth plugin a user stays listed for it, as a Go duration of at least `1h` |
| `providers` | `[]` | The auth plugins, by name in `kigumi.yml`, whose sign-ins are listed; empty for all. Leave out a plugin whose users the catalog lists already |

## Development

```sh
make build
make test
```
