# Backing up the plugins

What each plugin keeps on disk, whether to back it up, and what losing it costs. Core's own state, its audit log above all, is in core's [operations guide](../../kigumi/docs/operations.md#backup-and-restore).

Each plugin core runs keeps its files in its own data directory, `<dataDir>/<plugin>` (`server.dataDir` in kigumi.yml, `data` by default), mode `0700`, each file `0600`. A plugin core does not run gets one from `KIGUMI_DATA_DIR`. Plugins not listed keep nothing.

## What to back up

- **Back up:** losing it loses something nobody can rebuild, such as users or decisions people made.
- **Keys:** a secret. Back it up apart from the data it opens, or not at all where the table says losing it is harmless, so one stolen backup does not hold both.
- **Cache:** rebuilt by itself, at the cost the table says. Leave it out.

| Plugin | File | Holds | Back up | If lost |
|---|---|---|---|---|
| `audit` | `audit.db` | Recent events, restrictions and the key their pseudonyms are made with | Yes: `sqlite3 audit.db ".backup x.db"` | Events come back from core's log. Restrictions do not: restricted people's events show unmasked until placed again, and `RestrictionsKept` says so |
| `auth-basic` | `users.json` | Users and their password hashes | Yes | Nobody can sign in with a password |
| `auth-basic` | `session.key` | Ties each session to the password it signed in with | Key | Everyone signed in with a password signs in again |
| `auth-guest` | `guest.key` | Signs guest sessions | No | Guest sessions end |
| `auth-oidc` | `subjects.json` | Which provider account holds each user name | Yes | Each name goes to the next account that signs in with it |
| `auth-oidc` | `signins.json` | Sign-ins and their ID tokens, for signing out at the provider | No | Its users are signed out within a minute |
| `auth-oidc` | `grants.json` | Refresh tokens, sealed, for checking users still exist (`lookup`) | Yes | Until each user signs in again, their API tokens stop after `auth.credentials.ownerMaxIdle` |
| `auth-oidc` | `grants.key` | Opens `grants.json` | Key, apart | As `grants.json` lost |
| `auth-token` | `tokens.json` | API tokens' hashes, owners and dates; never the tokens | Yes | Every API token stops working |
| `auth-token` | `token.key` | Hashes the tokens; in production `keyFile` instead | Key, apart | Every API token stops working |
| `calendar` | `prefs.json` | People's calendar choices | Yes | People choose their layers again |
| `catalog` | `stars.json` | People's starred entities | Yes | Stars are gone |
| `catalog-source-git` | `checkout/` | Clones of the repositories | Cache | Cloned again at start |
| `catalog-source-ical` | `feeds/` | The last copy of each feed | Cache | Schedules are missing until the feeds answer |
| `catalog-source-signins` | `signins.json` | Users seen signing in | Cache | Users come back as they sign in |
| `docs-source-git` | `repos/` | Clones of the repositories | Cache | Cloned again at start |
| `event-intake` | `events.jsonl`, `events.jsonl.published` | The day of delivery events taken, and how far core has them | Yes, while it runs | Events taken and not yet published are lost; `listEvents` starts empty; an event sent again may be taken twice |
| `event-intake` | `received/` | Each IncomingWebhook's latest requests, with credentials left out | No | The Received tabs start empty |
| `notifications` | `inboxes.json`, `preferences.json`, `silences.json`, `deliveries.json`, `platform-health.json` | Inboxes, people's choices, silences, the delivery record, what platform health has told | Yes | Inboxes are empty, choices and silences gone; platform health tells open problems again |
| `notify-email` | `sent.json` | Deliveries sent in the last week | No | A delivery retried after a lost answer may be sent twice |
| `notify-webhook` | `sent.json` | Deliveries sent in the last week | No | A delivery retried after a lost answer may be sent twice |
| `notify-webhook` | `events/` | Each event subscription's queue, deliveries and dead letters, and how far it has read kigumi's events | Yes | Waiting events and dead letters are gone; each subscription is sent a resync |
| `registry` | `spool/` | Webhooks taken and not yet made into events | Yes, while it runs | Pushes taken and not yet published start no runs |
| `registry` | `events.jsonl`, `events.jsonl.published` | The events of the last day, and how far core has them | Yes, while it runs | Events made and not yet published start no runs; `listEvents` starts empty; a webhook sent again may start runs twice |
| `scm` | `spool/` | Webhooks taken and not yet made into events | Yes, while it runs | Changes taken and not yet published start no runs |
| `scm` | `events.jsonl`, `events.jsonl.published` | The events of the last day, and how far core has them | Yes, while it runs | Events made and not yet published start no runs; `listEvents` starts empty; a webhook sent again may start runs twice |
| `workflows` | `scm-cursor-since`, `registry-cursor-since`, `cdevents-cursor-since` | Since when each plugin's events start runs | No | Set anew when its cursor is lost too |
| `workflows` | `trigger-state.json` | The runs Workflow triggers follow, the runs, events and approvals that wait | Yes | What waited starts no runs; pull requests from forks have to be updated to ask again |
| `workflows` | `scm-cursor` | How far the scm plugin's events were read | Yes | Changes heard while it was lost start no runs; it begins after the newest |
| `workflows` | `registry-cursor` | How far the registry plugin's events were read | Yes | Pushes heard while it was lost start no runs; it begins after the newest |
| `workflows` | `cdevents-cursor` | How far the delivery events tools send were read | Yes | Events heard while it was lost start no runs; it begins after the newest |
| `workflows` | `trigger-decisions.jsonl` | What Workflow triggers decided in the last week, with git host logins | No | Trigger activity starts empty |
| `workflow-dagu` | `pauses.json` | Who paused each schedule, why and until when | Yes | Paused schedules stay paused in Dagu, without who or why |
| `workflow-dagu` | `watched-runs.json` | The runs already told of | No | Runs finished while it was lost may be told twice |

## How

- **Consistent:** stop kigumi, or copy each file whole: every plugin writes a file to a temporary one and renames it, so a copy never holds half a write. SQLite files (`audit.db`) need `.backup`, not a copy, while kigumi runs.
- **Together with core's:** back up the data directories with core's audit directory, at the same time, so a restore puts them back to one moment.
- **Restoring:** stop kigumi, put the files back with their modes (`0700` directories, `0600` files) and owner, start it. Then check the Status page: each plugin reports what it found, such as `RestrictionsKept`.
- **Keys:** in production, give the plugins that take one a key file from your secret store (`auth-token`'s `keyFile`, core's `audit.signingKeyFile`), so the data directory holds no key at all.
