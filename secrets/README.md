# secrets

Shows which secrets your teams have, how each one is and what uses it. **It never reads or shows a value.**

It asks the plugins that connect secret backends, such as [secret-store-vault](../secret-store-vault/README.md). Install it once, whatever number of backends you have.

| You want to | Read |
|---|---|
| Turn it on | [Quick start](#quick-start) |
| Let people see their secrets | [Permissions](#permissions) |
| Catch a missing secret in a pull request | [Pull requests](#pull-requests) |
| Know what the owner of a secret is told | [Notifications](#notifications) |

## Quick start

1. Connect a backend with [secret-store-vault](../secret-store-vault/README.md).
2. Add this plugin to `kigumi.yml`:

   ```yaml
   plugins:
     - name: secrets
   ```

3. Name a secret where something uses it, by its store and key:

   ```yaml
   apiVersion: kigumi/v1
   kind: Workflow
   metadata:
     name: deploy-service
   spec:
     owner: payments
     secrets:
       gitToken: {store: payments-prod, key: github, property: token}
   ```

4. Let people see them: see [Permissions](#permissions).

An app with many secrets can name a folder instead, with `spec.secretPaths`.

## Who can use a store

An entity can use a `SecretStore` when its owner owns the store, or is in the store's `sharedWith`. Who looks, or who starts a run, makes no difference.

Sharing a store lets the other team's entities use it. It doesn't let that team see what is in it.

## Permissions

**People** need two things to see secrets:

- `secrets.secret.discover` on the `SecretStore`
- `catalog.entity.read` on the store, and on the app or workflow they look at

Without a permission plugin, everyone can see them.

**The plugin** reads the catalog as itself. Grant it `catalog.entity.read` on every `SecretStore`, on what names secrets, and on what those refer to. What it can't read, it can't check.

Each time someone lists a store's secrets, or is refused, the audit trail has a `secrets.secret.discover` event with the store and the folder.

## What a secret's state means

| State | Meaning |
|---|---|
| `found` | It is there. It can still have a warning: `expiring`, `expired` or `rotationOverdue`. |
| `missing` | The store has no such key. |
| `deleted` | Its latest version was deleted, or has expired. |
| `propertyMissing` | The secret is there, without the property you named. |
| `notAllowed` | The backend doesn't let kigumi look up this one. |
| `notUsable` | The owner can't use the store, or the store isn't ready. |
| `unavailable` | The backend is down, and kigumi hasn't seen this secret since it started. |

**While a backend is down,** you see the last known state with its time. A secret never shows as missing because of an outage. Last known states are kept in memory for a day.

A `SecretStore` has a `Ready` condition on its page in the catalog.

## Pull requests

The catalog's check of proposed files includes secrets:

| What is wrong | Result |
|---|---|
| There is no such store or connection | Error |
| The owner can't use the store | Error |
| The store is outside its connection's limits | Error |
| The secret isn't there yet | Warning, or an error with `missingSecrets: error` |
| The backend is down | Warning |

Whether a secret is there is only told to someone who can see into the store. A check with no person behind it leaves that out. So nobody can use a pull request to find out what another team has.

## Notifications

The store's owner is told once when a secret that something names:

- goes missing or is deleted
- expires soon, has expired or is past its rotation date

Only the owner is told, not the teams the store is shared with. Secrets that are only in a folder of `secretPaths` have their warnings on the page, without a notification.

Secrets are checked when the catalog changes, and every `checkInterval`.

## Configuration

| Option | Default | What it does |
|---|---|---|
| `missingSecrets` | `warning` | What a pull request gets for a secret that isn't in its store yet: `warning`, or `error` to fail the check. |
| `expiryWarningDays` | `14` | How many days before it expires a secret shows as expiring and its owner is told. |
| `checkInterval` | `10m` | How often the named secrets are checked, `1m` to `24h`. |

The plugin keeps `seen.json` in its data directory: what owners were told, by the names of the secrets.

## Metrics

| Metric | What it counts |
|---|---|
| `secrets_stores` | SecretStores, by `connection` and `state`. |
| `secrets_named` | Secrets that entities name, by `connection` and `state`. |
| `secrets_store_requests_total` | Calls to the plugins that connect backends, by `connection`, `operation` and `result`. |
| `secrets_store_request_duration_seconds` | How long they took, by `connection` and `operation`. |
| `secrets_notifications_total` | Notifications to owners, by `topic` and `result`. |

The health condition `Connections` is false while a backend's plugin is down, or when two plugins have a connection with one name.

## Development

```sh
make build
make test
```
