# Routing

A plugin that sends a notification says what happened and to whom. The notifications plugin decides where it goes. This page explains how, and how a team changes it.

| Sent to | Goes to |
|---|---|
| A person | Their inbox. Their email too, if they opted in. |
| A group | Its members' inboxes, and where the group's [policy](#notification-policies) sends it. |

Email and webhooks are plugins of their own: [notify-email](../../notify-email/README.md) and [notify-webhook](../../notify-webhook/README.md).

## Notification policies

A `NotificationPolicy` in the catalog says where a group's notifications go. You change it like any other catalog entity, with a reviewed change:

```yaml
apiVersion: notify.kigumi/v1
kind: NotificationPolicy
metadata: {name: dev}
spec:
  group: dev
  routes:
    - to: email                # the group's profile.email in the catalog
      minSeverity: warning
    - to: webhook/dev-chat     # the OutgoingWebhook dev-chat, in the policy's namespace
      topics: [workflow-dagu/run-failed, workflow-dagu/run-recovered]
    - to: webhook/dev-pager
      minSeverity: danger
      match:
        - {name: label.env, op: "=", value: prod}
```

A merged change applies within a minute of the catalog having it. **Notifications → Preferences** shows the result.

| Field | Default | What it does |
|---|---|---|
| `group` | required | The group it is for. |
| `inbox` | `true` | Members get a copy in their inboxes. |
| `minSeverity` | `info` | Less severe ones are left out, on every channel. |
| `topics` | all | Only these topics, as `<plugin>/<topic>`. |
| `match` | | Only what all these [matchers](using.md#what-it-matches-matchers) match, on `plugin`, `topic`, `severity` and `label.<key>`. |
| `routes` | none | Where it goes besides inboxes, at most 20. |
| `mute` | none | [Regular quiet times](#mute-notifications-on-a-schedule), at most 20. |

A route has a `to`, and can have its own `minSeverity`, `topics` and `match`.

- **Every matching route sends,** so an alert can go to the chat and the pager. Two routes to the same place send once.
- **Required topics** go on every route, whatever its filters or the policy's.
- **`webhook/<name>`** is an [OutgoingWebhook](../../notify-webhook/README.md#outgoing-webhook) of the group, or one that is shared with it.
- **One policy per group.** A second one is ignored, and logged.
- **Without a policy,** the group has the [`groupDefaults`](../README.md#configuration) of the plugin.

The catalog needs this plugin's `schemas` directory in `extraKindSchemas`. See the [quick start](../README.md#quick-start).

### Mute notifications on a schedule

Use a mute for regular quiet times, and a [silence](using.md#silences) for a one-off such as an incident. Both hold notifications back, and [Deliveries](using.md#deliveries) shows what they held.

```yaml
  mute:
    - during: [jp-holidays]
      match:
        - {name: severity, op: "!=", value: danger}
      comment: Holidays; only danger gets through
```

- **`during`** names 1 to 10 [Schedule](../../../kigumi/docs/catalog-entities.md#schedule) entities. The mute works while any of them is active. A name alone is in `default`: write `schedule:ops/maintenance` for another namespace.
- **`match`** says what to hold back. It can also use `channel`, such as `email` or `webhook`.
- **`comment`** says why, and is required.

It covers members' inbox copies through the group, and the group's routes. Required topics, and what is sent to a member by name, still come.

### Route by time

```yaml
  routes:
    - to: webhook/dev-pager            # out of hours, warnings page too
      minSeverity: warning
      activeDuring: [out-of-hours]
    - to: webhook/dev-chat
      mutedDuring: [db-maintenance]    # held back in the window
```

| Field | While the schedule is active | Otherwise |
|---|---|---|
| `activeDuring` | The route sends. | The route doesn't exist: nothing is sent or recorded, required topics included. |
| `mutedDuring` | What it would send is held back and recorded. Required topics are sent. | The route sends. |

They work like Alertmanager's `active_time_intervals` and `mute_time_intervals`.

Several policies can use one Schedule. Its page lists them (`scheduleOf`), so you see what a change to it affects.

### When something is wrong

| Problem | What happens |
|---|---|
| The policy can't be read, such as a wrong matcher | It is ignored, and the group has the defaults. |
| A route goes to a destination that is gone, or that the group may not use | The delivery fails, with the reason. |
| A schedule doesn't exist or can't be used | Nothing is muted, and the route sends at any time. So a mistake loses nothing. |

You see problems in several places:

- **Before you merge,** with `kigumi catalog validate --server`. A destination or schedule that isn't there yet is only a warning, because the same change may add it.
- **On the catalog's Problems page,** and under your group in **Preferences**. A policy that can't be read shows only in the catalog.
- **On the policy's own page.**

| Condition | Reasons |
|---|---|
| `Ready` | `InEffect`, or `Ignored`, `RouteBroken`, `ScheduleProblem`, `Invalid` |
| `Muting` | `WindowOpen` while something is held back, with what does it. `Idle` otherwise. |

A Schedule's page shows `Active`: whether it is on now.

### See mutes and routes on the calendar

With the [calendar](../../calendar/README.md) plugin, turn on the layers **Notification mutes** and **Notification routes**. They show when mutes hold back and when time-bound routes send. You see only the policies and schedules you can read in the catalog, and never the notifications.

## Sent to a group

| Channel | Used when | Who gets it | Can a member change it? |
|---|---|---|---|
| Inbox | Unless the policy has `inbox: false` | Each direct member | Yes, for themselves: all of the group, or per topic |
| Email | The policy has a route `to: email` | The group's own address (`profile.email`), once | No |
| Destination | The policy has a route to it, such as `webhook/dev-pager` | That endpoint, once | No |

**Direct members only.** Members of the groups below don't get it. A sender that wants several groups names each.

## Sent to a person

| Channel | Used when | Can they change it? |
|---|---|---|
| Inbox | Always | Yes, per topic |
| Email | They opted in, or `personalEmail` is on. It goes to their `profile.email` in the catalog. | Yes, per topic |

## For everyone

- **Required topics,** such as a leaked API token, ignore these settings. They go to each person's inbox and own email, and on a group's active routes. Only a silence for everyone holds them back.
- **One copy each.** If you are reached by name and through two groups, you get one inbox copy. It comes if any of these ways would deliver it, and shows which one did.
- **No double email.** Personal email is only for what is sent to you by name, except for required topics. The rest goes to the group's address.
- **Service accounts and guests** get no notifications.
- **No address:** someone without `profile.email` gets no email. If they had asked for it, the delivery record shows that.

## Order of decisions

For each person or group, and each channel:

1. A required topic is delivered, unless a silence for everyone holds it back. On a route, `activeDuring` still counts.
2. The group's policy must take it. For anything but the inbox, a route must match and be active.
3. The person's choices apply: the topic, then the group.
4. Silences can hold it back: the person's, the group's or everyone's. Then a route's `mutedDuring`, then the group's mutes.
5. It goes to the inbox at once, and to other channels through the [delivery record](administration.md#the-delivery-record).

Each delivery records its route, such as `notificationpolicy.notify.kigumi:default/dev to webhook/dev-pager`. **Details** shows it.

## How it connects

An arrow goes from the entity that has the field to the one it names. In the catalog, both entities show it as a relation.

<!-- kinds: Made from the schemas by `go test -run TestPluginDocs -update` in sdk/go/. Edit those, not this part. -->

```mermaid
flowchart TB
    notificationpolicy_notify_kigumi("<b>NotificationPolicy</b>"):::plugin
    group("<b>Group</b>"):::core
    schedule("<b>Schedule</b>"):::data

    notificationpolicy_notify_kigumi -- "routesFor" --> group
    notificationpolicy_notify_kigumi -- "usesSchedule" --> schedule

    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef plugin fill:#7c3aed1f,stroke:#7c3aed,stroke-width:1.5px
    classDef data fill:#64748b1f,stroke:#64748b,stroke-width:1.5px
```

<!-- /kinds -->

## While kigumi starts

After a restart, the catalog may not have read every source yet, such as a git repository. The plugin then can't tell whether a group has a policy or a mute. So it waits:

- **Senders get `503` with `Retry-After`,** until the catalog has read everything and every channel has listed its destinations. They try again.
- **After two minutes** it routes with what the catalog has, and logs that.
- **Later,** when the catalog restarts, the last complete answer stays in use.

Meanwhile **Preferences** says that the catalog isn't complete. A route or mute whose schedule isn't listed yet shows *Not known yet*.
