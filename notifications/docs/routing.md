# Routing

The plugin is a hub: senders say what happened and to whom, and the hub decides where it goes. Senders never name a channel, so channels come and go without any sender changing. kigumi's inbox is one channel among others; others, such as [email](../../notify-email) and [webhooks](../../notify-webhook), are plugins that provide `notify-channel.v1`.

## Sent to a group

`to: group:default/dev`. The hub asks the catalog for the group's members when it is sent, and routes it by the group's [notification policy](#notification-policies): code in the catalog, reviewed like any other.

| Channel | The group's policy | Who gets it | Each member may override |
|---|---|---|---|
| Inbox | On unless the policy turns it off (`inbox: false`) | Each direct member, in their own inbox | Yes, for themselves: their copy off for that group, all of it or per topic |
| Email | A route `to: email`; it goes to the group's `profile.email` in the catalog | The group's mailbox, once | No: it is the team's mailbox |
| Destinations | A route `to: <channel>/<destination>`, such as `webhook/dev-pager`, to one the channel allows the group, such as the group's own [OutgoingWebhook](../../notify-webhook#outgoing-webhook) | That endpoint, once | No |

A group without a policy has the plugin's `groupDefaults`: inbox copies, and email when `groupDefaults.email` is on.

## Notification policies

A `NotificationPolicy` entity says how one group's notifications are routed. It lives with the team's other catalog entities, so routing is changed by a reviewed change to the catalog's source, not on a preferences page; **Notifications → Preferences** shows it, read-only, with a link to it.

```yaml
apiVersion: notify.kigumi/v1
kind: NotificationPolicy
metadata: {name: dev}
spec:
  group: dev
  minSeverity: info            # what the group takes at all, on every channel
  routes:
    - to: email                # the group's profile.email
      minSeverity: warning
    - to: webhook/dev-chat     # the OutgoingWebhook dev-chat, in the policy's namespace
      topics: [workflow-dagu/run-failed, workflow-dagu/run-recovered]
    - to: webhook/dev-pager
      minSeverity: danger
      match:
        - {name: label.env, op: "=", value: prod}
    - to: webhook/dev-pager    # out of hours, warnings page too
      minSeverity: warning
      activeDuring: [out-of-hours]
    - to: webhook/dev-chat
      mutedDuring: [db-maintenance]   # held back, and recorded, in the window
  mute:
    - during: [jp-holidays]    # Schedule entities, by ref
      match:
        - {name: severity, op: "!=", value: danger}
      comment: Holidays; only danger gets through
```

| Field | Default | What it does |
|---|---|---|
| `group` | | The group it routes. One policy a group; a second for the same group is ignored, and logged. |
| `inbox` | `true` | Members get it in their inboxes. |
| `minSeverity` | `info` | Less severe is left out on every channel. |
| `topics` | all | When set, the only topics (`<plugin>/<topic>`) the group takes. |
| `match` | | Matchers that must all match, as in a [silence](using.md#what-it-matches-matchers), on `plugin`, `topic`, `severity` and `label.<key>`. |
| `routes` | none | Where it goes besides inboxes, at most 20. Each has `to` and its own `minSeverity`, `topics` and `match`, and may have `activeDuring`, schedules it sends during, and `mutedDuring`, schedules it is held back during. |
| `mute` | none | Recurring silences of the group's, at most 20: each holds back what its `match` matches while any schedule of `during` is active, and says why (`comment`). |

- **Every matching route sends**, once each: a danger alert can go to the chat and the pager. Two routes to the same destination send once.
- **Required topics** go on every route, whatever its filter or the policy's.
- **Who may use a destination** is its channel's to say: an OutgoingWebhook is its owner's and those it is `sharedWith`. A route to another group's, or to one that is gone, is a failed delivery with the reason, and shows as a problem on the preferences page.
- **A broken policy**, one the hub cannot read, such as a matcher on `recipient`, is ignored, and logged: the group has the defaults until it is fixed.
- **Caught in review.** The hub checks policies for the catalog (`entity-validator.v1`) with the same code it routes with: a broken policy, a second one for a group, a route to a channel that is not installed, to a destination that does not exist or that the group may not use, a schedule that cannot be used. The catalog shows these against the entity on its Problems page, and `kigumi catalog validate --server` fails on them before a change merges; there, a destination or schedule not known yet is only a warning, since it may come with the same change.
- **Schedules** are [`Schedule`](../../catalog/docs/kinds.md#schedule) entities, named by ref: `jp-holidays`, or `schedule:ops/maintenance` in another namespace. One schedule serves every policy that names it, so a team's holidays or business hours are written once.
- **Mutes** hold back, while their schedules are active, what matches of what reaches members' inboxes through the group and of the group's routes, as a silence of the group's would; a mute's matchers may also name the `channel`, such as `email` or `webhook`. The delivery record says which mute held it back. A person named directly is not muted by their group. Required topics are never muted. A silence is for the one-off: an incident, a deploy; a mute is the rule, reviewed with the policy.
- **`activeDuring`** sends a route only while one of its schedules is active, such as chat in business hours and the pager outside them; required topics too, since they go on every route that is active. Out of its schedules the route does not apply, and nothing is recorded for it.
- **`mutedDuring`** holds back what a route would send while one of its schedules is active, such as the chat during a maintenance window, and records each delivery held back, with the route; never a required topic. As Alertmanager's `active_time_intervals` and `mute_time_intervals`: one says when the route applies, the other when what it sends is kept quiet.
- **Schedules make relations**: the policy is `usesSchedule` each schedule it names, and the Schedule's page lists what uses it (`scheduleOf`), so whoever changes or removes it sees what it affects.
- **A schedule that cannot be used**, one the catalog does not have or says is wrong, mutes nothing, and a route that names it sends at any time: nothing is lost to a mistake. It shows as a problem on the preferences page and against the policy in the catalog.
- **Each delivery records its route**, such as `notificationpolicy.notify.kigumi:default/dev to webhook/dev-pager`, under Details.
- The hub reads policies and schedules every 30 seconds, so a merged change applies within a minute of the catalog having it.
- **Only a complete catalog is routed by.** The catalog may answer before every source has, such as while a git source still clones after a restart, and says so (catalog.v1 `complete`). Until the hub has read policies and schedules from a complete catalog, and every channel has said what it is with every destination it has (notify-channel.v1 `complete`; a webhook channel reads its destinations from the catalog too), a send is answered `503` with `Retry-After`, so no group falls back to the defaults, and no mute is skipped, only because its policy or schedule is in a source not read yet; senders try again. Two minutes after the plugin starts it routes with what the catalog has, and logs that it does. A complete answer is kept while the catalog answers incompletely again, such as when the catalog restarts. Meanwhile the preferences page says the catalog has not read every source, and a route or mute whose schedule is not listed yet shows *Not known yet* rather than a problem.

The catalog loads the kind from this plugin's `schemas` directory with `extraKindSchemas`.

## Sent to a person

`to: user:default/alice`.

| Channel | Who gets it | The person may override |
|---|---|---|
| Inbox | Their inbox | Yes: any topic off, but required ones |
| Email | Nobody, unless they opt in or `personalEmail` is on; it goes to their `profile.email` in the catalog | Yes: per topic |

## Everywhere

- **Required topics.** A topic its sender declares `required`, such as a leaked API token, ignores every setting: it reaches each person's inbox and their own email, and a group's channels whatever the group takes. Only a silence for everyone holds it back.
- **One copy each.** A person can be reached more than one way: named directly, through a group, or through two groups. They get one inbox copy, kept if any of those ways would deliver it. Its `reason` says why it reached them: `{"type":"direct"}` when named, `{"type":"group","ref":"group:default/dev"}` through a group.
- **Direct members only.** A group reaches its direct members, not those of groups nested under it, plus its policy's routes. A sender that wants several groups names each.
- **No double email.** Personal email goes only for what names the person. What reaches them through a group goes to the group's mailbox, which the person reads already.
- **Silences** hold back what they match, within their scope ([using](using.md#silences)). A person reached two ways, one silenced, still gets it the other way.
- **Who is skipped.** Service accounts and guests get no notifications. A person without `profile.email` gets no email, and the delivery record says so.

## Order of decisions

For each person or group a notification reaches, per channel:

1. Required topic: deliver, unless a silence for everyone holds it back.
2. The group's policy: inbox on, the policy takes it, and for each other channel a route that matches and is active.
3. The person's choices: their topic choice, then their choice for that group.
4. Silences, the person's, the group's and everyone's, each within its scope; then the group's mutes.
5. Deliver: the inbox at once; other channels through the [delivery record](administration.md#the-delivery-record).
