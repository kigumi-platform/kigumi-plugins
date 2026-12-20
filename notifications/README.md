# notifications

kigumi's notifications hub. Other plugins send people notifications through it, such as that an API token of theirs expires soon, and it routes each one to the right people and channels: the kigumi inbox (the bell in the top bar and the **Notifications** page), and email or other channels when their plugins are installed.

## Features

- **Inbox and bell:** each person's notifications, the unread first and most severe first, the read greyed after them, with filters and search; nobody reads another's, administrators included. Each change to an inbox publishes `notifications.inbox.changed.v1` through core's event hub, to that person alone and without the notification in it, so their bell updates at once rather than on its next poll.
- **Unread badge:** the bell's count is a [badge](../../kigumi/docs/plugin-development.md#badges) (badge.v1, `notifications/unread`), the person's unread notifications in the tone of the most severe, so any sidebar entry can show it too (`plugins[].nav.badge: notifications/unread` in kigumi.yml, as the demo does for Home).
- **A hub, not a mailer:** senders say what happened and to whom; the hub picks channels, so channels come and go without senders changing. [Routing](docs/routing.md)
- **People choose:** per topic, inbox and email; per group, their own inbox copy; and which new notifications pop up while kigumi is open: urgent ones (danger, the default), all or none. The same ones can show as desktop notifications while kigumi is open but out of view or behind another app, turned on per browser on the preferences page (the shell's `desktopNotifications`). Required topics, such as a leaked token, reach everyone anyway.
- **Teams route as code:** a group's NotificationPolicy in the catalog says whether members get it, what the group takes, and routes to the team's email and webhooks by severity, topic and label, each route once; recurring mutes and routes by time follow `Schedule` entities, such as holidays and business hours. [Routing](docs/routing.md#notification-policies)
- **On the calendar:** with the [calendar](../calendar/README.md), when groups' mutes hold notifications back and when time-bound routes send, as two layers, Notification mutes and Notification routes, off until a person turns them on (`calendar-source.v1`). Each person sees the policies and schedules the catalog lets them read; notifications themselves never show.
- **Status on the catalog pages** (`entity-status.v1`): each NotificationPolicy shows `Ready` (`InEffect`, or `Ignored`, `RouteBroken`, `ScheduleProblem`, `Invalid`) and `Muting` (`WindowOpen` with which mute or muted route holds notifications back now, else `Idle`); each Schedule `Active` (on now or not). They follow the catalog at each change, and the clock: at the moment a schedule turns on or off, and every minute. While the catalog or a delivery plugin is still starting, they are read again within seconds.
- **Silences** like Alertmanager's: matchers with regular expressions, for yourself, your groups, a person or everyone, from any notification in one click; the group or person is told. [Using it](docs/using.md#silences)
- **Platform health:** tells the groups you name when a plugin or core has had a problem for two minutes, such as an audit sink down, again while it lasts, and when it is well again, with no Prometheus needed. [Platform health](docs/administration.md#platform-health)
- **Delivery record:** every email and other delivery with its status, the message as sent, retries with backoff, and Try again. Everyone sees their own; administrators everyone's. [Deliveries](docs/using.md#deliveries)
- **Administration apart:** everyone's deliveries, group routing and silences under the admin menu, with read and manage permissions per page. [Administration](docs/administration.md)
- **Safe by default:** plain text only, links stay on kigumi, senders only on their own declared topics, rate limits, audit logs.

## Documentation

| Page | For |
|---|---|
| [Using notifications](docs/using.md) | Everyone: the inbox, preferences, silences and deliveries |
| [Routing](docs/routing.md) | Where a notification goes, and why |
| [Administration](docs/administration.md) | Administrators: everyone's pages, permissions, retries, audit, storage |
| [Sending notifications](docs/sending.md) | Plugin authors: topics, the send call, labels, good senders |

## Quick start

```yaml
plugins:
  - name: notifications
    run: ./kigumi-plugins/notifications/bin/notifications
```

Teams route their notifications with NotificationPolicy entities ([routing](docs/routing.md#notification-policies)); the catalog loads the kind from this plugin's schemas:

```yaml
  - name: catalog
    config:
      extraKindSchemas: [./kigumi-plugins/notifications/schemas]
```

A plugin that sends lists `notify.v1` under `optional` and declares its topics:

```yaml
optional: [notify.v1]
notifications:
  - id: token-expiring
    title: API token expiring
    description: An API token of yours stops working soon
```

## Configuration

| Key | Default | Description |
|---|---|---|
| `retentionDays` | `90` | How many days a notification stays in an inbox, read or not (1 to 366). |
| `maxPerUser` | `500` | How many notifications one inbox keeps; the oldest go first (10 to 5000). |
| `maxRecipients` | `1000` | How many people one notification may go to, once groups are counted by their members (1 to 10000). |
| `sendsPerMinute` | `60` | How many notifications each plugin may send a minute, in bursts of as many (1 to 6000). |
| `deliveryAttempts` | `8` | How many times a delivery to a channel is tried before it is failed (1 to 20). |
| `groupDefaults.inbox` | `true` | For a group without a NotificationPolicy: whether members get it in their inboxes. |
| `groupDefaults.minSeverity` | `info` | For such a group: what is less severe is left out (`info`, `warning` or `danger`). |
| `groupDefaults.email` | `false` | For such a group: whether it goes once to the group's own address (`profile.email`). |
| `personalEmail` | `false` | Whether a person's own email gets what is sent to them by name, on topics they have not chosen for. They can turn it off per topic; required topics go by email anyway. |
| `silenceHistoryDays` | `7` | How many days an ended silence stays listed, marked Ended, to look back on, such as in an incident review (1 to 366). The audit log keeps every silence made and ended. |
| `platformHealth.routes` | none | Who is told when a plugin or core has a problem: each route's `to` (users and groups) gets the problems of the `plugins` and `conditions` it matches (globs; none is every one; `core` is core, `Healthy` a plugin not ready), as severe as `minSeverity` (`warning`, the default, or `danger`). Without routes nothing is told. [Platform health](docs/administration.md#platform-health) |
| `platformHealth.delay` | `2m` | How long a problem lasts before it is told, and how long it is gone before that is told (0s to 1h). |
| `platformHealth.remindEvery` | `4h` | How often a problem that lasts is told again; `0s` never (up to 168h). |
| `maxDeliveries` | `10000` | How many deliveries the record keeps; the oldest go first (100 to 100000). |

## Metrics

The plugin serves its metrics to core (`telemetry.metrics` in its manifest), which adds them to `/_kigumi/metrics` with `plugin="notifications"`, and [the SDK's metrics](../sdk/README.md#the-sdks-metrics) too. The channels count what they send themselves, in `notify_channel_*`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `notifications_received_total` | counter | `source`, `severity` | Notifications plugins sent through notify.v1, by the plugin that sent them |
| `notifications_inbox_items_total` | counter | `severity` | Inbox items made: one for each person a notification reached in kigumi |
| `notifications_deliveries_held_total` | counter | `channel`, `by` (`silence`, `mute`) | Deliveries a silence or a group's mute held back |
| `notifications_delivery_attempts_total` | counter | `channel`, `result` (`sent`, `retry`, `failed`) | Tries to hand a delivery to its channel; `failed` is for good: the channel refused it, attempts ran out, or it could not be addressed and was never tried |
| `notifications_delivery_latency_seconds` | histogram | `channel` | From a notification sent to its delivery sent, retries included |
| `notifications_deliveries_pending` | gauge | `channel` | Deliveries waiting to be sent or tried again, every 2 seconds; 0 for a channel with none waiting |
| `notifications_delivery_oldest_pending_seconds` | gauge | `channel` | How long the oldest delivery waiting has waited: a channel that is down shows here first |
| `notifications_platform_health_notices_total` | counter | `state` (`problem`, `reminder`, `resolved`) | [Platform health](docs/administration.md#platform-health) notifications sent, each to the people of one or more routes |

## API

Its pages call `/api/notifications/...` ([openapi.yml](openapi.yml)): the caller's notifications, marking them read and dismissing them; their preferences; their groups' routing; silences; the channels there are; and deliveries, with `scope=all` for everyone's. Other plugins send through `notify.v1` ([sending](docs/sending.md)), and the shell's bell reads `inbox.v1`.
