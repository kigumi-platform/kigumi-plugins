# audit

Search who did what in kigumi. You get an **Audit** page, and an **Audit** tab on catalog entities, with the recent weeks of [kigumi's audit log](../../kigumi/docs/operations/audit.md).

The plugin keeps its own copy of the log, for 90 days unless you change it. To keep the log for years, add another sink such as [audit-sink-s3](../audit-sink-s3/README.md).

## Quick start

```yaml
plugins:
  - name: audit
    run: ./kigumi-plugins/audit/bin/audit
audit:
  sinks:
    - plugin: audit      # without this, the plugin gets no events
```

It needs a permission plugin, such as [permission-rbac](../permission-rbac/README.md), so it never runs with everything open. Then grant:

| To | Permission |
|---|---|
| Your security team and auditors | `audit.event.read` and `audit.export.create` |
| The owners of components and other entities | `audit.entity.read` on what they own |
| Whoever answers data protection requests | `audit.restriction.manage` |

The plugin gets every event the log files still hold, also when you add it later.

| You want to | Read |
|---|---|
| Find an event | [Search](#search) |
| Know who sees what | [Who sees what](#who-sees-what) |
| Give events to an auditor or a SIEM | [Exports](#exports) |
| Keep events longer, or less long | [Retention](#retention) |
| Hide someone who asked to be erased | [Restrict a person's events](#restrict-a-persons-events) |
| Run and back up the plugin | [Operations](#operations) |

## Search

### The Audit page

The page at `/audit` lists events, newest first.

- **Filter** by time, type, activity, outcome, severity, actor, resource, trace and correlation id. `core.session.*` finds every type that starts with `core.session.`.
- **Share a search** by sending its link. The filters are in the address.
- **Live** adds new events that match, every 5 seconds.
- **Details** shows every field, the event as kigumi wrote it, and until when it is kept.

Details also shows:

- **Flow:** who acted, through which plugins, and on what.
- **Changes:** each field that changed, before and after. A sensitive field shows only that it changed.
- **Related events:** everything with the same correlation id, such as all events of one workflow run, oldest first.

The filters suggest what the store has from the last 30 days, among the events you can read. You can type anything older. They are [pickers](../ui-shell/docs/plugin-pages.md#kigumi-picker): `audit/type`, `audit/actor`, `audit/resource` and `audit/trace`.

### The Audit tab

An entity's tab shows what was done to it. For some entities it shows more:

| Entity | Also shows |
|---|---|
| User, service account | What they did. |
| Group | What its members did, and what was done to what it owned. |

For a group, membership and ownership are those at the time of each event.

### In a terminal

`kigumi audit query`, `kigumi audit tail` and `kigumi audit export` use the same API. They and the API can also filter by who owned the resource at the time (`owner`). See [Work with the audit trail](../../kigumi/docs/cli.md#work-with-the-audit-trail).

### Can you trust an event?

The plugin checks each event as it arrives: its hash, its link to the event before it, and the signature of each checkpoint. Every event has one of these marks:

| Mark | Meaning |
|---|---|
| Signed | A checkpoint with a valid signature covers it. |
| Not signed yet | The next checkpoint will cover it. |
| Broken | It fails a check. The page shows why. |

The page's status line shows, for each kigumi instance, how far the log is signed and how many events are broken. The health condition `ChainIntact` turns false at the first broken one.

## Who sees what

| Permission | On | Lets you |
|---|---|---|
| `audit.event.read` | | Read every event, on the page and every Audit tab, and the store's status. |
| `audit.entity.read` | An entity | Read its Audit tab. |
| `audit.export.create` | | Export every event, and make bundles for auditors. |
| `audit.restriction.manage` | | Restrict people's events, lift restrictions, and see who is restricted. |

- **Everyone who is signed in** sees what they did themselves, and can export it. Guests see nothing.
- **The Audit tab** shows only to those who can read it.
- **`audit.export.create` is as strong as `audit.event.read`.** Whoever has it can export every event, even without the other.
- **Legal holds** have kigumi's own permissions: `core.audit.hold.read` to see them, `core.audit.hold.manage` to place and release them.

### Reading is recorded too

| Type | When |
|---|---|
| `audit.events.read` | Someone reads other people's events. Once in 10 minutes for the same filters. |
| `audit.events.export` | Someone exports events. |
| `audit.restriction.create`, `audit.restriction.lift` | Someone restricts a person's events, or lifts it. |

An export or a restriction is recorded before it happens. If that fails, it is refused.

## Exports

| Format | For |
|---|---|
| JSON lines | Your own tools. Events are as kigumi wrote them. |
| [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) | SIEMs and data lakes. |
| CSV | Spreadsheets. |
| Bundle | Auditors. |

The first three hold what your search finds, with [restricted people](#restrict-a-persons-events) hidden. Without `audit.export.create`, they hold only what you did yourself. This answers a person's request for their own data (GDPR Art. 15), as does `kigumi audit export --mine`.

**The bundle** holds every event of a time range of at most 366 days. It goes on to the next checkpoint, so that all of them are signed. In it are the events, the public keys, a README and a `MANIFEST.json` with who exported it, when, and the SHA-256 of each file. An auditor checks it with:

```sh
kigumi audit verify --key <key> audit/<instance>
```

Give auditors the public key yourself, apart from the bundle. A key from inside it proves only that the bundle fits together.

## Retention

By default the store keeps every event for 90 days. Rules can keep some longer, or less long:

```yaml
config:
  retention:
    days: 90
    rules:
      - {types: ["core.session.*"], days: 400}
      - {classes: [account_change], days: 730}
```

The first rule an event matches decides. If a rule has several of `types`, `classes` and `severities`, all must match. An event that matches no rule is kept for `days`.

This is only about the plugin's copy. kigumi's log and the other sinks have their own retention.

### Legal holds

A [legal hold](../../kigumi/docs/operations/audit.md#legal-holds) keeps events whatever the retention, such as during a lawsuit. The store keeps what it covers, as kigumi's log does.

**Legal holds** on the page lists, places and releases them. A hold can cover an actor, a resource or what it owned, a type, one correlation id and a time span. An event must match all you set. With none, the hold covers every event.

- Each hold has a reason, such as a case number.
- It can have a review date. After it, the list shows **review overdue**.
- Holds are released, never deleted.

Details names the holds that keep an event, only for those with `audit.event.read`, because a reason can name a case.

## Restrict a person's events

Someone may ask you to erase their events while the law requires you to keep the log (GDPR Art. 17(3)). Restrict their events instead (Art. 18). The plugin then hides who they are, and deletes nothing. [Privacy](../../kigumi/docs/operations/privacy.md#someone-asks-to-be-erased) explains when to do this.

On the page, open **Restrictions**. You give a reason, such as the request's ticket, and type the person's ref again. The page first shows how many events it covers.

- **It covers events up to a cutoff,** which is now unless you set an earlier time.
- **You can't restrict your own events.**
- **A person has one restriction at a time.** To change it, lift it and place a new one.
- **Restrictions are lifted, never deleted.** The audit log names the person only by the pseudonym.

### What is hidden

In their events, and in others' events about them:

| Value | Shows as |
|---|---|
| Their ref | A pseudonym: `pseudo:` and 16 characters, always the same for a person. |
| Their sessions, addresses, token ids and browsers | `restricted` |

This holds on the page, in Details, in the Audit tabs, in searches, in the filters' suggestions and in exports. Details shows when values are hidden.

**Searching** for the person finds only their events after the cutoff. Searching for the pseudonym finds those before it.

### What is not hidden

- **The bundle for auditors.** It is the evidence the law keeps the log for.
- **Their own events, from themselves.**
- **Text someone typed** that names them another way, such as in a reason.
- **kigumi's log and the other sinks.** Only their retention deletes events.

## Configuration

| Key | Default | Description |
|---|---|---|
| `retentionDays` | `90` | Days to keep events, 1 to 3650. The same as `retention.days`: set only one. |
| `retention` | | How long to keep events, by kind. See [Retention](#retention). |
| `retention.days` | `90` | Days to keep events that match no rule, 1 to 3650. |
| `retention.rules` | none | Up to 50 rules. Each has `days` and at least one of `types`, `classes` and `severities`. |
| `entityTab` | see below | Which entities have the Audit tab. |
| `entityTab.match` | | An [entity selector](../../kigumi/docs/catalog-entities.md#entity-selectors). A `filter` (CEL) is refused. `not` needs a catalog that supports it. |

**A type** in a rule is exact, or a prefix that ends in `*`. **A class** is one of [kigumi's event classes](../../kigumi/docs/audit-events.md#fields), such as `authentication`.

**Without `entityTab`,** these kinds have the tab: component, API, resource, system, domain, workflow, instance, user, group and service account.

## Operations

### Storage and backup

The store is `store.db` in the plugin's data directory, or in [PostgreSQL](../../kigumi/docs/configuration/database.md). It holds a full copy of the recent events, so limit who can read it. Use PostgreSQL for a busy kigumi: many people can then search while old events are deleted.

- **Events are also in kigumi's log,** so you can fill the store again. Stop kigumi, delete the cursor `<audit.dir>/<instance>/sinks/audit.json`, and start kigumi. While it runs, it writes the cursor again. The legal holds come back with the next batch.
- **Restrictions are only here,** and so is the key their pseudonyms are made with. Without a backup, a lost store shows restricted people again. The health condition `RestrictionsKept` then turns false. Restore a backup, or place them again: **Restrictions** lists each lost one with **Place again**. The log doesn't name the person, so the reason must tell you who it was. Once all are placed again, the condition turns true within a minute.

See [Backup](../guides/backup.md) for all plugins.

### Health

| Condition | False when |
|---|---|
| `StoreReady` | The database can't be used. Searches answer `503`, and kigumi keeps the events until it is back. |
| `StoreWritable` | The last batch couldn't be saved. kigumi sends it again. |
| `ChainIntact` | An event doesn't link or verify. Also when a number the store has comes again with another event, such as after kigumi's log was restored from an older backup. |
| `RestrictionsKept` | The audit log has a restriction that the store lost. |

The page works in all cases but the first.

### Size

About 2 KiB per event, indexes included. The retention limits it, and legal holds add to it. Every batch is synced to disk before kigumi hears it was taken. Old events are deleted every hour.

### Metrics

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `audit_events_received_total` | counter | `instance` | Events taken from core and kept |
| `audit_chain_problems_total` | counter | `instance` | Events that don't link to the one before, and checkpoints that don't verify. Look into any: an event was edited or lost |
| `audit_events_pruned_total` | counter | | Events deleted for being past their retention |
| `audit_events_held` | gauge | | Events that only a legal hold still keeps |
| `audit_holds_active` | gauge | | Active legal holds, as of the last batch |
| `audit_store_events` | gauge | | Events in the store |
| `audit_store_bytes` | gauge | | Size of the store's database |
| `audit_query_duration_seconds` | histogram | `op` (`events`, `export`) | How long reading events took |

## Development

```sh
make build
make test
```
