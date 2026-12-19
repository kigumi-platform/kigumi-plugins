# audit

The **Audit** page and an **Audit tab** on catalog entities: core's audit trail of recent weeks, to search, follow and export. The plugin is an audit sink ([`audit-sink.v1`](../../kigumi/docs/operations.md#audit-sinks)): core sends it every event it writes, and it keeps them in a store of its own (SQLite in its data directory) for as long as its retention says, and longer for what core's legal holds cover. The other sinks, such as [audit-sink-s3](../audit-sink-s3/README.md), keep the trail for as long as you must.

## Features

- **The Audit page** (`/audit`): events newest first, filtered by time, type (`core.session.*` for a prefix), activity, outcome, severity, actor, resource, trace id and correlation id. The API and `kigumi audit query` also filter by the resource's owner at the time (`owner`). The filters are in the address, so a search is a link to share. **Live** adds new events that match the filters on top, every 5 seconds, while ticked. **Details** shows every field and the event as core wrote it, to copy:
  - **Flow:** who acted, each plugin the action came through, and what it was done to.
  - **Changes:** each field the action changed, before and after; a sensitive field only says it changed.
  - **Related events:** for an event with a correlation id, such as a workflow run's, every event of that action, oldest first, each with its Details.
- **The Audit tab** on an entity's page: what was done to it; on a user or service account, what it did too; on a group, what its members did as members (the groups each event recorded then), and what was done to what it owned then.
- **The chain:** each event is checked as it arrives: its hash, its link to the event before it, and the signature of each checkpoint, with the public keys core sends. Each event says whether it is **signed** (a verified checkpoint after it covers it), **not signed yet**, or **broken**, and why. The page's status line says, per core instance, how far the chain is signed and how many events are broken; the health condition `ChainIntact` turns False at the first.
- **Exports**: everyone signed in may export what they did themselves (GDPR's right of access, `kigumi audit export --mine`); those with `audit.export.create`, the events a search picks. As JSON lines, as core wrote them; as [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) events in JSON lines, for SIEMs and data lakes; or as CSV; with what restrictions hide hidden; and a **bundle for auditors**: every event of a time range, on to the next checkpoint so they are all signed, as an audit directory with the public keys, a `MANIFEST.json` (who exported it, when, the SHA-256 of each file) and a README. `kigumi audit verify --key <key> audit/<instance>` checks it as it would core's own files.
- **Retention:** each event is kept for the days of the first rule it matches, by type, class or severity, else the default (see Configuration). Details says until when.
- **Legal holds** (**Legal holds** on the page): core's holds ([kigumi's operations.md](https://kigumi.sadman.xyz/kigumi), Audit log), which keep the events they cover, in core's log and here, whatever the retention says, until released, such as while a lawsuit or an investigation needs them. The page lists them, for those with `core.audit.hold.read`, and places and releases them through core's API, for those with `core.audit.hold.manage`: on the events of an actor, on a resource (or what it owned), of a type (`core.session.*` for a prefix), of one action (correlation id) and in a time span, each when set; with none, every event. Each has a reason, such as a case number, and may have a review date, after which the list marks it **review overdue**. Holds are released, never deleted. Core sends the active ones with each batch, so the store keeps what they cover, and an event's Details names the holds that keep it, for those with `audit.event.read`.
- **Restrictions** (**Restrictions** on the page, GDPR Art. 18): when a person asks for their events to be erased but the law has the trail kept (Art. 17(3)), restrict them instead. Nothing is changed or deleted, here, in core's log or in the sinks; retention deletes them in time. What the store answers hides the person in their events up to the restriction's cutoff, and in others' events about them:
  - **What is hidden:** their ref shows as a pseudonym (`pseudo:` and 16 hex characters, the same for the same person, unguessable without the store's key), and their sessions, addresses, token ids and browsers as `restricted`. Text someone typed that names them otherwise, such as a reason, is not changed.
  - **Where:** the page, Details, the Audit tabs, searches, the pickers and exports. Searching for the person finds only their events after the cutoff; searching for the pseudonym finds those before it. Details says when an event's values are hidden.
  - **Not hidden:** the bundle for auditors, which is the evidence the law keeps the trail for; and the person's own events from the person.
  - **Placing one:** needs `audit.restriction.manage`, a reason (such as the request's ticket), and the person's ref typed again. The page first says how many events it covers. You may not restrict your own events, and a person has one restriction at a time.
  - **Recorded:** placing and lifting are events of the trail (`audit.restriction.create`, `audit.restriction.lift`), naming the person only by the pseudonym, and refused when the trail cannot record them. Restrictions are lifted, never deleted.
- **Pickers** ([`picker.v1`](../ui-shell/docs/plugin-pages.md#kigumi-picker)) for the page's filters: `audit/type`, `audit/actor`, `audit/resource` and `audit/trace` offer what the store holds of the last 30 days, newest first, of the events the user may read: everyone's with `audit.event.read`, else only their own. Anything older can still be typed.
- **`kigumi audit query|tail|export`** call the same API from a terminal.

## Who sees what

| Permission | Resource | Grants |
|---|---|---|
| `audit.event.read` | | Every event, on the page and every Audit tab, and the store's status |
| `audit.export.create` | | Exports of every event and bundles. Without it, people export only what they did themselves |
| `audit.restriction.manage` | | Restricting and lifting people's events, and seeing who is restricted. Give it to whoever answers data protection requests; nobody has it by default |
| `audit.entity.read` | the entity | Its Audit tab, such as for the entity's owners. The tab shows only to those who hold it, or `audit.event.read` |

- Everyone else signed in sees, on the page, only what they did themselves, and how long each is kept, but not which holds keep it: a hold's reason may name a case. Guests see nothing.
- Legal holds are core's, and so are their permissions: `core.audit.hold.read` to see them, `core.audit.hold.manage` to place and release them.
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
| `retentionDays` | `90` | How many days of events the store keeps, 1 to 3650; older ones are deleted each hour, but for those core's legal holds cover. The same as `retention.days`: set one |
| `retention` | | How long the store keeps events, by kind |
| `retention.days` | `90` | Days to keep the events no rule matches, 1 to 3650 |
| `retention.rules` | none | Up to 50 rules, the first an event matches says its days: `types` (exact, or a prefix ending in `*`), `classes` (such as `authentication`) and `severities`, each of which, when set, must match, and `days`. Such as `[{types: ["core.session.*"], days: 400}, {classes: [account_change], days: 730}]` |
| `entityTab` | | The Audit tab on catalog entity pages; unset, components, APIs, resources, systems, domains, workflows, instances, users, groups and service accounts |
| `entityTab.match` | | Entities that get the Audit tab: an entity selector (kigumi's docs/catalog-entities.md, "Entity selectors"), including `not` (needs a catalog that applies it). A `filter` (CEL) is refused |

## Operations

- **Store:** `audit.db` in the plugin's data directory (`KIGUMI_DATA_DIR`), SQLite in WAL mode, every batch synced to disk before core hears it was taken. Back it up as any SQLite file (`sqlite3 audit.db ".backup x.db"`). Its events are never the only copy: a store filled again gets them from core's files. Its restrictions and the key their pseudonyms are made with are only here: a store lost without a backup shows restricted people's events unmasked, which `RestrictionsKept` then says, until they are placed again. [Backup](../guides/backup.md)
- **Health:** `StoreWritable` says whether the last batch was written; `ChainIntact` whether every event received linked and verified, and is `False` too when an event comes with a seq the store already has but other content, as when core's log was restored from an older backup; `RestrictionsKept` whether every restriction the trail records is in the store. None stops the page: core sends a failed batch again.
- **Size:** about 1 KiB an event. The retention bounds it; holds keep more.
- **Holds are core's:** the store keeps a copy of those core last sent, so it needs no backup for them; a store filled again gets them with the next batch.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `audit_events_received_total` | counter | `instance` | Events taken from core and kept |
| `audit_chain_problems_total` | counter | `instance` | Events that did not link to the one before, or checkpoints that did not verify. Any is worth a look: an edited or lost event |
| `audit_events_pruned_total` | counter | | Events deleted for being past their retention |
| `audit_events_held` | gauge | | Events past their retention that legal holds keep |
| `audit_holds_active` | gauge | | Core's active legal holds, as its last batch said |
| `audit_store_events` | gauge | | Events in the store |
| `audit_store_bytes` | gauge | | Size of the store's database |
| `audit_query_duration_seconds` | histogram | `op` (`events`, `export`) | How long reading events took |

## Development

```sh
make build
make test
```
