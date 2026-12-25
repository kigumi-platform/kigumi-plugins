# notifications

Lets plugins tell people things, such as that a workflow failed or an API token expires soon. Each person gets an inbox in kigumi, with a bell in the top bar. With other plugins installed, notifications also go to email and webhooks.

- **People choose** what reaches them, per topic, and can silence things for a while.
- **Teams decide** where their notifications go, such as a chat or a pager, in the catalog.
- **Every email and webhook call is recorded,** with its status and its message.
- **Problems with kigumi itself** can be sent to the people who run it, also without Prometheus.

## Quick start

```yaml
plugins:
  - name: catalog
    config:
      extraKindSchemas: [./kigumi-plugins/notifications/schemas]   # lets teams route their notifications
  - name: notifications
    run: ./kigumi-plugins/notifications/bin/notifications
```

Add [notify-email](../notify-email/README.md) and [notify-webhook](../notify-webhook/README.md) to send outside kigumi.

| You want to | Read |
|---|---|
| Use your inbox, choose what reaches you, silence something | [Using notifications](docs/using.md) |
| Send your team's notifications to a chat, pager or mailbox | [Routing](docs/routing.md) |
| See everyone's deliveries, or hear when kigumi has a problem | [Administration](docs/administration.md) |
| Send notifications from your plugin | [Sending notifications](docs/sending.md) |

## Configuration

| Key | Default | Description |
|---|---|---|
| `retentionDays` | `90` | Days a notification stays in an inbox, read or not, 1 to 366. |
| `maxPerUser` | `500` | Notifications one inbox keeps, 10 to 5000. The oldest go first. |
| `maxRecipients` | `1000` | People one notification may go to, with groups counted by their members, 1 to 10000. |
| `sendsPerMinute` | `60` | Notifications each plugin may send a minute, 1 to 6000. It can send that many at once. |
| `deliveryAttempts` | `8` | Tries before a delivery has failed, 1 to 20. See [Retries](docs/administration.md#retries). |
| `maxDeliveries` | `10000` | Deliveries the record keeps, 100 to 100000. The oldest go first. |
| `personalEmail` | `false` | Email people what is sent to them by name, unless they turn a topic off. When `false`, they opt in per topic. |
| `groupDefaults.inbox` | `true` | For a group without a [NotificationPolicy](docs/routing.md#notification-policies): members get a copy in their inboxes. |
| `groupDefaults.minSeverity` | `info` | For such a group: leave out what is less severe. `info`, `warning` or `danger`. |
| `groupDefaults.email` | `false` | For such a group: send one email to the group's own address (`profile.email`). |
| `silenceHistoryDays` | `7` | Days an ended silence stays listed, 1 to 366. |
| `platformHealth.routes` | none | Who is told when kigumi or a plugin has a problem. See [Platform health](docs/administration.md#platform-health). |
| `platformHealth.delay` | `2m` | How long a problem must last before it is told, and be gone before that is told, `0s` to `1h`. |
| `platformHealth.remindEvery` | `4h` | How often a lasting problem is told again, up to `168h`. `0s` is never. |

Required topics, such as a leaked API token, go by email whatever `personalEmail` is.

## Security

- **Inboxes are private.** Nobody can read another person's, administrators included.
- **Plugins send only on their own topics,** and only so many a minute.
- **Links stay on kigumi,** and text is plain text. A notification can't carry markup or a link to another site.
- **Sends, silences and retries are logged** for audits. See [Audit](docs/administration.md#audit).

## Metrics

kigumi adds these to `/_kigumi/metrics` with `plugin="notifications"`, along with [the SDK's metrics](../sdk/README.md#the-sdks-metrics). What the channels send themselves is in `notify_channel_*`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `notifications_received_total` | counter | `source`, `severity` | Notifications sent, by the plugin that sent them |
| `notifications_inbox_items_total` | counter | `severity` | Inbox copies made: one for each person reached |
| `notifications_deliveries_held_total` | counter | `channel`, `by` (`silence`, `mute`) | Deliveries a silence or a group's mute held back |
| `notifications_delivery_attempts_total` | counter | `channel`, `result` (`sent`, `retry`, `failed`) | Tries to hand a delivery to its channel. `failed` is for good: refused, out of tries, or without an address |
| `notifications_delivery_latency_seconds` | histogram | `channel` | From the notification to its delivery, retries included |
| `notifications_deliveries_pending` | gauge | `channel` | Deliveries waiting for their first or next try |
| `notifications_delivery_oldest_pending_seconds` | gauge | `channel` | How long the oldest one has waited. A channel that is down shows here first |
| `notifications_platform_health_notices_total` | counter | `state` (`problem`, `reminder`, `resolved`) | [Platform health](docs/administration.md#platform-health) notifications sent |

## API

The pages use `/api/notifications/...`, described in [openapi.yml](openapi.yml): the inbox, preferences, group routing, silences and deliveries. `scope=all` answers everyone's deliveries or silences. It covers only the caller's own inbox.

Other parts of kigumi use:

| For | Use |
|---|---|
| Sending from a plugin | [`notify.v1`](docs/sending.md) |
| The bell in the top bar | `inbox.v1` |
| The unread count on any sidebar entry | The [badge](../../kigumi/docs/plugins/badges.md) `notifications/unread`, as `plugins[].nav.badge` in `kigumi.yml` |
| Hearing that an inbox changed | The event `notifications.inbox.changed.v1`. Only that person gets it, and it doesn't hold the notification. |
