# Backing up the plugins

What each plugin keeps on disk, whether to back it up, and what happens if you lose it. For core's own files, above all its audit log, see core's [backup guide](../../kigumi/docs/operations/backup.md).

Each plugin has its own folder, `<dataDir>/<plugin>`. `server.dataDir` in kigumi.yml sets `dataDir`, which is `data` by default. For a plugin that core doesn't run, you set the folder with `KIGUMI_DATA_DIR`.

With [PostgreSQL](../../kigumi/docs/configuration/database.md), what is in `store.db` here is in the database instead, and so are core's sessions. Back that up.

Plugins that aren't listed here keep nothing.

## What to back up

| In the table | Means |
|---|---|
| Yes | Nobody can rebuild it, such as users or people's choices. |
| Yes, while it runs | It also holds work that isn't done yet, such as events not yet passed on. |
| Key | A secret. Keep it apart from the data it opens, so that one stolen backup doesn't have both. You can leave it out if you accept the cost in the table. |
| Cache | It is rebuilt by itself. Leave it out. |
| No | You can lose it, at the cost in the table. |

| Plugin | File | Holds | Back up | If lost |
|---|---|---|---|---|
| `audit` | `store.db` | Recent events, restrictions and the key their pseudonyms are made with | Yes | Events come back from core's log. Restrictions do not: restricted people's events show unmasked until you place them again on the Audit page. `RestrictionsKept` turns false |
| `auth-basic` | `store.db` | Users with their password hashes, and the key that ties each session to a password | Yes | Nobody can sign in with a password |
| `auth-guest` | `store.db` | The key guest sessions are signed with | No | Guest sessions end |
| `auth-oidc` | `store.db` | Which provider account holds each user name, sign-ins with their ID tokens, and refresh tokens, encrypted (`lookup`) | Yes | Each name goes to the next account that signs in with it. Its users are signed out within a minute. Until each signs in again, their API tokens stop after `auth.credentials.ownerMaxIdle` |
| `auth-oidc` | `grants.key` | Opens the refresh tokens; in production `keyFile` instead | Key, apart | Until each user signs in again, their API tokens stop after `auth.credentials.ownerMaxIdle` |
| `auth-token` | `store.db` | API tokens' hashes, owners and dates; never the tokens | Yes | Every API token stops working |
| `auth-token` | `token.key` | Hashes the tokens; in production `keyFile` instead | Key, apart | Every API token stops working |
| `calendar` | `store.db` | People's calendar choices | Yes | People choose their layers again |
| `catalog` | `store.db` | People's starred entities, what plugins report about entities | Yes | Stars are gone. Plugins report again within minutes |
| `catalog-source-git` | `checkout/` | Clones of the repositories | Cache | Cloned again at start |
| `catalog-source-ical` | `feeds/` | The last copy of each feed | Cache | Schedules are missing until the feeds answer |
| `catalog-source-signins` | `store.db` | Users seen signing in | Cache | Users come back as they sign in |
| `docs-source-git` | `repos/` | Clones of the repositories | Cache | Cloned again at start |
| `end-of-life` | `store.db` | The last public dates of software, which images run, what is in them, the days on which results changed, and what teams were told | Yes | The dates and images are read again; the chart of past days starts empty; teams are told once more |
| `event-intake` | `store.db` | The day of delivery events taken, how far core has them, and each IncomingWebhook's latest requests with credentials left out | Yes, while it runs | Events taken and not yet published are lost; `listEvents` and the Received tabs start empty; an event sent again may be taken twice |
| `notifications` | `store.db` | Inboxes, people's choices, silences, the delivery record, what platform health has told | Yes | Inboxes are empty, choices and silences gone; platform health tells open problems again |
| `notify-email` | `store.db` | Deliveries sent in the last week | No | A delivery retried after a lost answer may be sent twice |
| `notify-webhook` | `store.db` | Each event subscription's queue, deliveries and dead letters, how far it has read kigumi's events, and the notifications sent in the last week | Yes, while it runs | Waiting events and dead letters are gone; each subscription is sent a resync; a notification retried after a lost answer may be sent twice |
| `registry` | `store.db` | Webhooks taken and not yet made into events, the events of the last day, how far core has them, and the software in images | Yes, while it runs | Pushes taken and not yet published start no runs; `listEvents` starts empty; a webhook sent again may start runs twice; the software in images is read again |
| `scm` | `store.db` | Webhooks taken and not yet made into events, the events of the last day, and how far core has them | Yes, while it runs | Changes taken and not yet published start no runs; `listEvents` starts empty; a webhook sent again may start runs twice |
| `scorecards` | `store.db` | How each entity does on each scorecard, when that changed, the last facts, and what owners were told | Yes | Results are worked out again, the history is gone; owners may be told of near dates again |
| `secrets` | `store.db` | What owners were told of their secrets, by name; never a value | No | Owners are told of open problems again |
| `scan-upload` | `store.db` | The SBOMs and scan results that were sent, and by whom | Yes | What was sent is not known until CI sends it again |
| `security` | `store.db` | The last public lists, which images run, what was found in them, since when each problem is known and which risks are accepted since when. Also how each service stood in the past, and what teams were told | Yes | The findings are read again within a day; every problem counts as new, so due dates start again and teams are told once more; the past is empty |
| `workflows` | `store.db` | The runs, events and approvals that Workflow triggers follow or wait for, how far each plugin's events were read, and what triggers decided in the last week, with git host logins | Yes | What waited starts no runs; changes, pushes and events heard while it was lost start none either; pull requests from forks have to be updated to ask again; trigger activity starts empty |
| `workflow-dagu` | `store.db` | Who paused each schedule, why and until when, and the runs already told of | Yes | Paused schedules stay paused in Dagu, without who or why; runs finished while it was lost may be told twice |

## Make a backup

1. **Export the records.** This takes what is in every `store.db`, and what core knows of people, from files or PostgreSQL, while kigumi runs:

    ```sh
    kigumi db export -o records.zip
    ```

    The file holds password hashes and keys. Keep it as you keep secrets.

2. **Copy core's audit directory at the same time,** so that a restore brings both back to one moment.
3. **Copy the key files** in the table, to another place than the export.

With PostgreSQL you can use its own backups instead of the export. They also let you go back to any moment.

In production, give plugins their keys from your secret store, with the `keyFile` of `auth-token` and `auth-oidc` and core's `audit.signingKeyFile`. Those keys are then not in the data directory.

## Restore one

1. Stop kigumi.
2. Put back the audit directory and the key files, with their owner and modes: `0700` for directories and `0600` for files.
3. Import the records. `--replace` deletes the ones that are there:

    ```sh
    kigumi db import records.zip --replace
    ```

    To restore one plugin, add its name.

4. Start kigumi.
5. Look at the Status page. Plugins report what they found, such as `RestrictionsKept`.
