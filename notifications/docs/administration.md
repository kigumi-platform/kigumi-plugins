# Administration

**Notifications** in the admin section of the user menu has everyone's: every delivery, every group's routing and every silence. It uses the same pages as people's own, under `/notifications/admin/`, so administrators keep their own notifications apart from everyone's. **Your own notifications** links back.

## Permissions

With a permission plugin, such as [permission-rbac](../../permission-rbac), each page has a read and a manage permission; manage includes read. Without one, members manage their own groups and nobody has these pages.

| Permission | For | Allows |
|---|---|---|
| `notifications.groups.manage` | Members | Their own groups: silence for them, see what went to them |
| `notifications.admin.deliveries.read` | Helpdesk, auditors | Every delivery, and the message each sent |
| `notifications.admin.deliveries.manage` | Administrators | Try anyone's failed delivery again |
| `notifications.admin.silences.read` | Helpdesk, auditors | Everyone's silences |
| `notifications.admin.silences.manage` | Administrators | Silence for everyone, any group or any person, and end anyone's silence |

The menu item shows to holders of any of the `admin` permissions, and each tab to holders of its read or manage permission; Group routing to holders of either read. A reader sees the pages without Try again or New silence. No permission changes a group's routing: that is a change to its NotificationPolicy in the catalog, under the catalog's own review.

The [starter policy](../../permission-rbac/examples/policies/starter.yaml) gives every member `notifications.groups.manage` and admins everything. A helpdesk that looks into what went out without changing anything:

```yaml
apiVersion: rbac.kigumi/v1
kind: Role
metadata: {name: notifications-helpdesk}
spec:
  permissions:
    - notifications.admin.deliveries.read
    - notifications.admin.silences.read
---
apiVersion: rbac.kigumi/v1
kind: RoleBinding
metadata: {name: helpdesk-notifications}
spec:
  role: notifications-helpdesk
  subjects: [group:default/helpdesk]
```

## Deliveries

Every delivery, newest first, filtered by status and channel. **Everyone's** or **Yours and your teams'**; on everyone's, rows to you are marked **you** and rows to a group you are in **your team**. Details and Try again work as on people's own page ([using](using.md#deliveries)).

## Group routing

Every group's NotificationPolicy you may read in the catalog, each linked to its entity, with what is wrong with it as the channels are now, such as a route to a webhook that is gone or the group may not use, and the defaults of groups without one. Read-only: a policy is changed in the catalog's source ([routing](routing.md#notification-policies)). A policy the hub cannot read at all is left out and logged, and its group has the defaults.

## Silences

Everyone's silences, to end any. A new silence is for:

- **Everyone:** holds back anything, required topics too (logged with a warning). For incidents and drills.
- **A group:** as its members would silence for it. For a team's maintenance window, on their behalf. Its members are told.
- **A person:** theirs: it shows on their Silences page, made by you, and they may end it, and they are told. Required topics still reach them. To stop everything to someone, such as an account being closed, silence for everyone with a Recipient matcher.

Ended silences stay listed, marked Ended, for `silenceHistoryDays` (7 by default), for looking back, such as in an incident review; then they are forgotten. The [audit log](#audit) keeps every silence made and ended, for as long as your log pipeline does.

## The delivery record

Each delivery to a channel other than the inbox, and each inbox copy a silence held back, is recorded: the channel, to whom (with the address), the notification, its status, the tries, the next try, the last error and the channel's last answer. The record keeps the newest `maxDeliveries`, each for `retentionDays` at most.

### Retries

A worker hands pending deliveries to their channel in the background, four at a time; sending a notification never waits for it.

| The channel answers | The hub |
|---|---|
| `202` | Marks it sent, with the channel's answer, such as the mail server's reply |
| `429`, `5xx`, or cannot be reached | Tries again after 30 seconds, then twice as long each time up to an hour, honouring `Retry-After`, up to `deliveryAttempts` tries; then failed |
| Another `4xx` | Marks it failed at once: it never will be sent, such as an address the mail server refuses |

Each delivery has an id the channel keeps, so a retry after a lost answer is not sent twice.

### What went out

**Details** asks the channel for the message as it sends it (`notify-channel.v1` `preview`): an email's From, To, Subject and text. A channel without it shows the notification's fields.

## Platform health

The hub can tell people when a plugin or core has a problem, for kigumis without Prometheus and Alertmanager, or as well as them. It reads core's status every 30 seconds:

- **A problem** is a plugin core does not see ready (told as the condition `Healthy`), or a condition `False`, a plugin's own or core's (such as `AuditSinksCurrent`). `Error` conditions and plugins unhealthy or stopped are `danger`; `Warning` conditions and plugins degraded or still starting are `warning`; `Info` conditions are never told.
- **Told** once a problem lasted `delay` (2 minutes), again every `remindEvery` (4 hours) while it lasts, and once it has been gone for `delay`. A problem that gets worse, such as degraded to unhealthy, is told again at once. A problem shorter than `delay` is never told.
- **One notification a plugin:** its problems together, with a link to the Status page. Each replaces the plugin's last one in an inbox, so an inbox shows where each plugin stands. Labels `plugin`, `state` (`problem`, `reminder`, `resolved`) and `conditions` let a [silence](#silences) hold back one plugin's, such as during maintenance.
- **Who:** the routes say. Each sends the problems it matches to its users and groups; groups route on by their NotificationPolicy, such as to the on-call team's webhook.

```yaml
platformHealth:
  routes:
    - to: [group:default/platform]            # everything, as severe as warning
    - plugins: [core, audit*]                 # the audit trail
      to: [group:default/security]
    - conditions: [Healthy]                   # plugins down
      minSeverity: danger
      to: [group:default/on-call]
  delay: 2m
  remindEvery: 4h
```

Without routes nothing is told, and the hub's `PlatformHealth` condition says `Off`. When it cannot read core's status it says `StatusUnreadable` (an Error, which Prometheus alerts on); when it cannot route a notification, `SendFailed`, and it tries again 30 seconds later. What it has told is kept in `platform-health.json`, so a restart tells nothing twice.

Messages come from the plugins' conditions, which admins see on the Status page. Route them to people who may see the status (`core.status.read`): a message can name hosts or paths.

## Audit

Logged with `audit=true`, for a log pipeline or SIEM:

- each send: the sender, topic, `to`, how many people it reached and the `dedupeKey`;
- each silence made and ended: who, its scope, owner, matchers, times and comment; a silence for everyone with a warning;
- each delivery tried again: who and which;
- each platform health notification: the plugin, its state and its routes' users and groups.

## Storage

In its data directory, each file mode 0600: inboxes (`inboxes.json`), people's choices (`preferences.json`), silences (`silences.json`) the delivery record (`deliveries.json`) and what platform health has told (`platform-health.json`). An inbox file that cannot be read is moved to `inboxes.json.corrupt` and the plugin starts empty. One kigumi replica keeps them; several need a shared store, which is not there yet.
