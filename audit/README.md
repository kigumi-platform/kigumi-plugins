# audit

The **Audit** page and an **Audit tab** on catalog entities: core's audit trail of recent weeks, to search, follow and export. The plugin is an audit sink ([`audit-sink.v1`](../../kigumi/docs/operations.md#audit-sinks)): core sends it every event it writes, and it keeps them in a store of its own (SQLite in its data directory) for as long as `retentionDays` says. The other sinks, such as [audit-sink-s3](../audit-sink-s3/README.md), keep the trail for as long as you must.

## Features

- **The Audit page** (`/audit`): events newest first, filtered by time, type (`core.session.*` for a prefix), activity, outcome, severity, actor, resource, trace id and correlation id. The API and `kigumi audit query` also filter by the resource's owner at the time (`owner`). The filters are in the address, so a search is a link to share. **Live** adds new events that match the filters on top, every 5 seconds, while ticked. **Details** shows every field and the event as core wrote it, to copy:
  - **Flow:** who acted, each plugin the action came through, and what it was done to.
  - **Changes:** each field the action changed, before and after; a sensitive field only says it changed.
  - **Related events:** for an event with a correlation id, such as a workflow run's, every event of that action, oldest first, each with its Details.
- **The Audit tab** on an entity's page: what was done to it; on a user or service account, what it did too; on a group, what its members did as members (the groups each event recorded then), and what was done to what it owned then.
- **The chain:** each event is checked as it arrives: its hash, its link to the event before it, and the signature of each checkpoint, with the public keys core sends. Each event says whether it is **signed** (a verified checkpoint after it covers it), **not signed yet**, or **broken**, and why. The page's status line says, per core instance, how far the chain is signed and how many events are broken; the health condition `ChainIntact` turns False at the first.
- **Exports**, for those who may: the events a search picks as JSON lines, exactly as core wrote them, or as CSV; and a **bundle for auditors**: every event of a time range, on to the next checkpoint so they are all signed, as an audit directory with the public keys, a `MANIFEST.json` (who exported it, when, the SHA-256 of each file) and a README. `kigumi audit verify --key <key> audit/<instance>` checks it as it would core's own files.
- **Pickers** ([`picker.v1`](../ui-shell/docs/plugin-pages.md#kigumi-picker)) for the page's filters: `audit/type`, `audit/actor`, `audit/resource` and `audit/trace` offer what the store holds of the last 30 days, newest first, of the events the user may read: everyone's with `audit.event.read`, else only their own. Anything older can still be typed.
- **`kigumi audit query|tail|export`** call the same API from a terminal.

## Who sees what

| Permission | Resource | Grants |
|---|---|---|
| `audit.event.read` | | Every event, on the page and every Audit tab, and the store's status |
| `audit.export.create` | | Exports and bundles |
| `audit.entity.read` | the entity | Its Audit tab, such as for the entity's owners. The tab shows only to those who hold it, or `audit.event.read` |

- Everyone else signed in sees, on the page, only what they did themselves. Guests see nothing.
- The plugin requires a permission provider (`permission.v1`), so it never runs with everything open.
- Reading other people's events is recorded in the audit trail itself (`audit.events.read`), once in 10 minutes for the same filters, not at every refresh. Every export is recorded (`audit.events.export`) before it is made; when the trail cannot take that, the export is refused.

## Quick start

```yaml
plugins:
  - name: audit
    run: ./kigumi-plugins/audit/bin/audit
audit:
  sinks:
    - plugin: audit
```

Grant the permissions, such as with [permission-rbac](../permission-rbac/README.md): `audit.event.read` and `audit.export.create` to your security team or auditors, `audit.entity.read` to the owners of what they own.

Core sends the plugin the whole trail from the first event its files still hold: set up later, it catches up. To fill an emptied store again, delete its cursor (`<audit.dir>/<instance>/sinks/audit.json`) and restart core.

## Configuration

| Key | Default | Description |
|---|---|---|
| `retentionDays` | `90` | How many days of events the store keeps for searching, 1 to 3650; older ones are deleted each hour |
| `entityTab` | | The Audit tab on catalog entity pages; unset, components, APIs, resources, systems, domains, workflows, instances, users, groups and service accounts |
| `entityTab.match` | | Entities that get the Audit tab: an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not` (needs a catalog that applies it). A `filter` (CEL) is refused |

## Operations

- **Store:** `audit.db` in the plugin's data directory (`KIGUMI_DATA_DIR`), SQLite in WAL mode, every batch synced to disk before core hears it was taken. Back it up as any SQLite file (`sqlite3 audit.db ".backup x.db"`), or not at all: it can be filled again from core's files and is never the only copy.
- **Health:** `StoreWritable` says whether the last batch was written; `ChainIntact` whether every event received linked and verified. Neither stops the page: core sends a failed batch again.
- **Size:** about 1 KiB an event. `retentionDays` bounds it.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `audit_events_received_total` | counter | `instance` | Events taken from core and kept |
| `audit_chain_problems_total` | counter | `instance` | Events that did not link to the one before, or checkpoints that did not verify. Any is worth a look: an edited or lost event |
| `audit_events_pruned_total` | counter | | Events deleted for being older than `retentionDays` |
| `audit_store_events` | gauge | | Events in the store |
| `audit_store_bytes` | gauge | | Size of the store's database |
| `audit_query_duration_seconds` | histogram | `op` (`events`, `export`) | How long reading events took |

## Development

```sh
make build
make test
```
