# Administration

**Notifications** in the admin section of the user menu has everyone's deliveries, group routing and silences. These pages are apart from your own, under `/notifications/admin/`. You can't read anyone's inbox.

| You want to | Read |
|---|---|
| Let others see or manage these pages | [Permissions](#permissions) |
| Find out why someone got no email | [Deliveries](#deliveries) |
| Stop notifications during an incident | [Silences](#silences) |
| Hear when a plugin has a problem | [Platform health](#platform-health) |
| Find who sent or silenced something | [Audit](#audit) |

## Permissions

| Permission | For | Lets you |
|---|---|---|
| `notifications.groups.manage` | Members | Silence for your own groups, and see what was sent to them |
| `notifications.admin.deliveries.read` | Helpdesk, auditors | See every delivery, and its message |
| `notifications.admin.deliveries.manage` | Administrators | Also try anyone's failed delivery again |
| `notifications.admin.silences.read` | Helpdesk, auditors | See everyone's silences |
| `notifications.admin.silences.manage` | Administrators | Also silence for everyone, any group or any person, and change or end any silence |

- **Manage includes read.**
- **You see a tab** if you have its read or manage permission. **Group routing** shows with either read permission.
- **No permission changes a group's routing.** That is a change to its NotificationPolicy in the catalog.
- **Without a permission plugin,** members manage their own groups, and nobody has the administration pages.

The [starter policy](../../permission-rbac/examples/policies/starter.yaml) gives everyone `notifications.groups.manage`, and admins everything.

### Example: a helpdesk that can only look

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

Every delivery, newest first. Filter by status and channel, or switch from **Everyone's** to **Yours and your teams'**. Rows to you are marked **you**, and rows to your groups **your team**. The rest works as on [people's own page](using.md#deliveries).

## Group routing

Every group's NotificationPolicy that you can read in the catalog, with its problems, and the defaults for groups without one. It is read-only: [change a policy in the catalog](routing.md#notification-policies).

A policy that can't be read isn't listed. It is logged, and its group has the defaults.

## Silences

Everyone's silences. You can [change, end or repeat](using.md#change-end-or-repeat-a-silence) any of them, and make one for:

| For | Use it for | Good to know |
|---|---|---|
| Everyone | Incidents and drills | It holds back required topics too, which is logged as a warning. |
| A group | A team's maintenance, on their behalf | Its members are told. |
| A person | Someone who asks for it | They are told, and can change or end it. Required topics still reach them. |

To stop everything to one person, such as someone who has left, silence for everyone with a Recipient matcher.

Ended silences stay under **Past silences** for `silenceHistoryDays`, 7 by default, such as for an incident review. The [audit log](#audit) keeps a record of all of them.

## The delivery record

Every delivery outside the inbox is recorded, and every inbox copy a silence held back. A record has the channel, the recipient and address, the notification, the status, the tries, the last error and the channel's last answer.

The plugin keeps the newest `maxDeliveries`, for at most `retentionDays`.

### Retries

Sending a notification never waits for its deliveries. They go out in the background, four at a time.

| The channel answers | What happens |
|---|---|
| `202` | Sent. The record keeps the channel's answer, such as the mail server's reply. |
| `408`, `429`, `5xx`, or nothing | Tried again. |
| Another `4xx` | Failed at once, such as for an address the mail server refuses. |

The next try comes after 30 seconds, then twice as long each time, up to an hour. A longer `Retry-After` from the channel counts, also up to an hour. After `deliveryAttempts` tries, 8 by default, it has failed.

Each delivery has an id that the channel remembers. A retry after a lost answer is therefore not sent twice.

### What went out

**Details** asks the channel for the message as it sends it. For an email, that is From, To, Subject and text. If a channel can't show its messages, you see the notification's fields.

## Platform health

The plugin can tell people when kigumi or a plugin has a problem, also without Prometheus and Alertmanager:

```yaml
platformHealth:
  routes:
    - to: [group:default/platform]            # everything
    - plugins: [core, audit*]                 # the audit trail
      to: [group:default/security]
    - conditions: [Healthy]                   # plugins that are down
      minSeverity: danger
      to: [group:default/on-call]
  delay: 2m
  remindEvery: 4h
```

> [!WARNING]
> Messages can name hosts and paths. Send them only to people who may see the Status page (`core.status.read`).

**A route** sends the problems it matches to its users and groups. Groups then route them on with their own policy, such as to a pager.

| Field of a route | Default | Means |
|---|---|---|
| `to` | required | Users and groups to tell. |
| `plugins` | all | Plugin names. `core` is kigumi itself. |
| `conditions` | all | Condition types, such as `AuditSinksCurrent`. `Healthy` is a plugin that isn't ready. |
| `minSeverity` | `warning` | `warning` or `danger`. |

`plugins` and `conditions` can use `*`. Without routes, nobody is told.

### What counts as a problem

| Severity | Problem |
|---|---|
| `danger` | A plugin that is unhealthy or stopped, or a false condition of severity `Error`. |
| `warning` | A plugin that is still starting, or a false condition of severity `Warning`. |
| Not told | A false condition of severity `Info`. A plugin that is degraded: it waits for another one, which is told about instead. |

### When people are told

The plugin reads kigumi's status every 30 seconds.

- **A problem** is told once it has lasted `delay`, 2 minutes by default. A shorter one is never told.
- **While it lasts,** a reminder comes every `remindEvery`, 4 hours by default.
- **If it gets worse,** such as from starting to unhealthy, they are told at once.
- **When it is over,** they are told once it has been gone for `delay`.

There is one notification per plugin, with all its problems and a link to the Status page. It replaces the earlier one in each inbox. A restart tells nothing twice.

To hold one plugin's back, such as during maintenance, make a [silence](#silences) on its labels: `plugin`, `state` (`problem`, `reminder` or `resolved`) and `conditions`.

### Is it working?

The plugin's own condition `PlatformHealth` shows it on the Status page:

| Reason | Means |
|---|---|
| `Watching` | It works. |
| `Off` | There are no routes. |
| `StatusUnreadable` | Several reads of kigumi's status in a row failed. This is an error, which Prometheus alerts on. |
| `SendFailed` | A notification couldn't be routed. It is tried again after 30 seconds. |

## Audit

These log lines have `audit=true`, for your log pipeline or SIEM:

| Event | Has |
|---|---|
| A notification is sent | Sender, topic, `to`, number of recipients, `dedupeKey` |
| A silence is made or ended | Who, its scope, owner, matchers, times and comment |
| A silence is changed | The same, with the values before (`oldEndsAt` and so on). `newSilence` is the one that took over, if any. |
| A silence for everyone holds back a required topic | The silence, topic and recipient. A warning. |
| A delivery fails for good | The delivery, channel, recipient and error. A warning. |
| Someone tries a delivery again | Who, and which |
| A platform health notification is sent | The plugin, its state, and who was told |

## Storage

Inboxes, people's choices, silences, the delivery record and what platform health has told are in `store.db` in the plugin's data directory, or in [PostgreSQL](../../../kigumi/docs/configuration/database.md).

When the database is away, `kigumi plugin status notifications` shows `StoreReady` as false. A plugin that sends a notification then gets `503`, and should try again.
