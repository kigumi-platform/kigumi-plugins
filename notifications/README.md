# notifications

kigumi's notifications hub. Other plugins send people notifications through it, such as that an API token of theirs expires soon, and it routes each one to the person's channels. Its own channel is the kigumi inbox: the bell in the shell's header (`inbox.v1`) and the **Notifications** page in the user menu.

## What it does and does not do

- Plugins send with `notify.v1` ([contract](../../kigumi/spec/capabilities/notify.v1/openapi.yml)): `POST /_kigumi/cap/notify.v1/notifications` with their plugin token and `{"to","topic","title","body","link","severity","dedupeKey","labels"}`. A plugin sends only on the topics its manifest declares (`notifications`); core names the sender, so no plugin sends on another's topics. Anything else is refused: `403` without a sending plugin, `400 unknown_topic` for a topic the sender does not declare.
- `to` names users (`user:default/alice`) and groups (`group:default/dev`). A group goes to its members as the catalog has them when it is sent, each person once; someone named and in a group counts as named. Service accounts get no notifications. Groups need a catalog (`catalog.v1`): without one, or for a group it does not have, the send is `400`.
- Notifications are plain text, never markup, and a `link` is a path on kigumi (`/tokens/`), never another site, so a notification cannot send anyone elsewhere. A notification with the same sender, topic and `dedupeKey` as one a person has replaces it, unread again, so reminders do not pile up.
- Each person sees only their own notifications, on the page and through the bell; nobody, administrators included, reads another's. Guests and service accounts have none.
- Each send is logged with `audit=true`: the sender, topic, `to`, how many people it reached and the `dedupeKey`.
- A plugin may send `sendsPerMinute` a minute, in bursts of as many; past that, `429` with `Retry-After`. At most `maxRecipients` people per notification (`413`).

## How notifications are routed

The plugin is a hub: senders say what happened and to whom, and the hub decides where it goes. Senders never name a channel, so channels come and go without any sender changing. kigumi's inbox is one channel among others.

**Sent to a group** (`to: group:default/dev`). Each group has settings, on the **Notifications → Settings** page. Its members change them, or, with a permission plugin, those it grants `notifications.groups.manage`; holders of `notifications.admin.groups.manage` change any group's, under [administration](#administration).

| Channel | The group's setting | Who gets it | Each member may override |
|---|---|---|---|
| Inbox | On unless the group turns it off (`groupDefaults.inbox`) | Each direct member, in their own inbox | Yes, for themselves: their copy off for that group, all of it or per topic |
| Email | Off unless the group turns it on (`groupDefaults.email`); it goes to the group's `profile.email` in the catalog | The group's mailbox, once | No: it is the team's mailbox |
| Destinations | None unless the group names some, as `<channel>/<name>` (such as `webhook/ops`); the URL and secret are in that channel plugin's config, never here | That endpoint, once | No |

A group may also take only some topics, and leave out what is below a severity (`minSeverity`), on every channel.

**Sent to a person** (`to: user:default/alice`)

| Channel | Who gets it | The person may override |
|---|---|---|
| Inbox | Their inbox | Yes: any topic off, but required ones |
| Email | Nobody, unless they opt in or `personalEmail` is on; it goes to their `profile.email` in the catalog | Yes: per topic |

Everywhere:

- A topic its sender declares `required`, such as a leaked API token, ignores every setting: it reaches each person's inbox and their own email, and a group's channels whatever the group takes.
- A person can be reached more than one way: named directly, through a group, or through two groups. They still get one copy in their inbox, kept if any of those ways would deliver it. Its `reason` says why it reached them: `{"type":"direct"}` when named, `{"type":"group","ref":"group:default/dev"}` through a group. More types (such as an entity's owner, or someone watching it) can come later without a change to the field.
- A group reaches only its direct members, not the members of groups nested under it, plus its own email and destinations. A sender that wants several groups names each of them.
- Personal email goes only for what names the person, not for what reaches them through a group: a group that wants email has its own mailbox.
- Channels other than the inbox are plugins that provide `notify-channel.v1` ([contract](../../kigumi/spec/capabilities/notify-channel.v1/openapi.yml)), such as [notify-email](../notify-email). Without one, only the inbox is there.

## Silences

A silence holds back, for a while, what matches it, like an Alertmanager silence. It has matchers on `plugin`, `topic`, `severity`, `channel`, `recipient`, `group` (the group it came through) and `label.<key>` (labels a sender adds, such as `entity`), each with `=`, `!=`, `=~` or `!~` (regular expressions match the whole value); all must match. It ends at a time, at most 90 days on, or when someone ends it, and needs a comment.

| Scope | Made by | Holds back | Required topics |
|---|---|---|---|
| `user` | Anyone, for themselves; holders of `notifications.admin.silences.manage` for anyone, who then see it and may end it | What would reach them | Not held back |
| `group` | Members with `notifications.groups.manage`, for their groups; holders of `notifications.admin.silences.manage`, for any | What reaches the group's members through it, and its email and destinations | Not held back |
| `global` | Holders of `notifications.admin.silences.manage` | What reaches anyone | Held back, and logged with a warning |

A person reached two ways, one silenced, still gets it the other way. What a silence holds back is in the delivery record as `silenced`, naming it. Silences are logged with `audit=true` when made and ended; ended ones stay listed a week.

## The delivery record

Each delivery to a channel other than the inbox, and each inbox copy a silence held back, is recorded: the channel, to whom, the notification, its status (`pending`, `sent`, `failed`, `silenced`), attempts and the last error. A worker hands pending ones to their channel in the background, four at a time; sending never waits for it. What fails for a while (`429`, `5xx`, a channel not reachable) is tried again after 30 seconds, then twice as long each time up to an hour, honouring `Retry-After`, up to `deliveryAttempts` tries; what the channel refuses (other `4xx`) is not. Everyone sees their own deliveries and their groups' on **Notifications → Deliveries**: what went to them by name, their inbox copies a silence held back, and what went to a group they are in at the group's own address, when they may change its settings. Each shows the message as its channel sent it (an email's From, To, Subject and text) and the delivery's facts; a failed one can be tried again. The whole record is under [administration](#administration). It keeps the newest `maxDeliveries`, for `retentionDays`.

## Administration

**Notifications** in the admin section of the user menu has everyone's, on the same pages as people's own, so administrators keep their own notifications apart from everyone's. Each page has a read and a manage permission; manage includes read, and the menu item shows to holders of any read or manage permission:

| Page | Read (`notifications.admin.<area>.read`) | Manage (`notifications.admin.<area>.manage`) |
|---|---|---|
| Deliveries (`deliveries`) | Every delivery, those to you and your groups marked | Try anyone's failed delivery again |
| Group settings (`groups`) | Every group with settings, and any group found | Change any group's settings |
| Silences (`silences`) | Everyone's silences | Make silences for everyone (which hold back required topics too), any group or any person, and end anyone's |

Read alone suits those who look into what went out, such as a helpdesk. `notifications.groups.manage` is for members: their own groups' settings, silences for them, and what went to them; without a permission plugin every member has it, and nobody has the pages above. The API takes `scope=all` on `/deliveries`, `/groups` and `/silences` for the same.

## Storage

In its data directory, each file mode 0600: inboxes (`inboxes.json`), each at most `maxPerUser` notifications, kept `retentionDays`; people's choices (`preferences.json`); group settings (`groups.json`); silences (`silences.json`); the delivery record (`deliveries.json`). An inbox file that cannot be read is moved to `inboxes.json.corrupt` and the plugin starts empty. One kigumi replica keeps them; several need a shared store, which is not there yet.

## Quick start

```yaml
plugins:
  - name: notifications
    run: ./kigumi-plugins/notifications/bin/notifications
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
| `groupDefaults.inbox` | `true` | For a group that has not chosen its own settings (on the settings page, which win): whether members get it in their inboxes. |
| `groupDefaults.minSeverity` | `info` | For such a group: what is less severe is left out (`info`, `warning` or `danger`). |
| `groupDefaults.email` | `false` | For such a group: whether it goes once to the group's own address (`profile.email`). |
| `personalEmail` | `false` | Whether a person's own email gets what is sent to them by name, on topics they have not chosen for. They can turn it off per topic; required topics go by email anyway. |
| `maxDeliveries` | `10000` | How many deliveries the record keeps; the oldest go first (100 to 100000). |

## API

Its pages call `/api/notifications/...` ([openapi.yml](openapi.yml)): the caller's notifications, marking them read and dismissing them; their preferences; group settings; silences; the channels there are; and, for administrators, the delivery record.
