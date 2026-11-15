# Routing

The plugin is a hub: senders say what happened and to whom, and the hub decides where it goes. Senders never name a channel, so channels come and go without any sender changing. kigumi's inbox is one channel among others; others, such as [email](../../notify-email) and [webhooks](../../notify-webhook), are plugins that provide `notify-channel.v1`.

## Sent to a group

`to: group:default/dev`. The hub asks the catalog for the group's members when it is sent. Each group has settings on **Notifications → Settings**. Its members change them, or, with a permission plugin, those it grants `notifications.groups.manage`; holders of `notifications.admin.groups.manage` change any group's.

| Channel | The group's setting | Who gets it | Each member may override |
|---|---|---|---|
| Inbox | On unless the group turns it off (`groupDefaults.inbox`) | Each direct member, in their own inbox | Yes, for themselves: their copy off for that group, all of it or per topic |
| Email | Off unless the group turns it on (`groupDefaults.email`); it goes to the group's `profile.email` in the catalog | The group's mailbox, once | No: it is the team's mailbox |
| Destinations | None unless the group names some, as `<channel>/<name>` (such as `webhook/ops`); the URL and secret are in that channel plugin's config, never here | That endpoint, once | No |

A group may also take only some topics, and leave out what is below a severity (`minSeverity`), on every channel. A group that has never chosen has `groupDefaults`.

## Sent to a person

`to: user:default/alice`.

| Channel | Who gets it | The person may override |
|---|---|---|
| Inbox | Their inbox | Yes: any topic off, but required ones |
| Email | Nobody, unless they opt in or `personalEmail` is on; it goes to their `profile.email` in the catalog | Yes: per topic |

## Everywhere

- **Required topics.** A topic its sender declares `required`, such as a leaked API token, ignores every setting: it reaches each person's inbox and their own email, and a group's channels whatever the group takes. Only a silence for everyone holds it back.
- **One copy each.** A person can be reached more than one way: named directly, through a group, or through two groups. They get one inbox copy, kept if any of those ways would deliver it. Its `reason` says why it reached them: `{"type":"direct"}` when named, `{"type":"group","ref":"group:default/dev"}` through a group.
- **Direct members only.** A group reaches its direct members, not those of groups nested under it, plus its own email and destinations. A sender that wants several groups names each.
- **No double email.** Personal email goes only for what names the person. What reaches them through a group goes to the group's mailbox, which the person reads already.
- **Silences** hold back what they match, within their scope ([using](using.md#silences)). A person reached two ways, one silenced, still gets it the other way.
- **Who is skipped.** Service accounts and guests get no notifications. A person without `profile.email` gets no email, and the delivery record says so.

## Order of decisions

For each person or group a notification reaches, per channel:

1. Required topic: deliver, unless a silence for everyone holds it back.
2. The group's settings: inbox on, topic taken, severity at or above `minSeverity`.
3. The person's choices: their topic choice, then their choice for that group.
4. Silences: the person's, the group's and everyone's, each within its scope.
5. Deliver: the inbox at once; other channels through the [delivery record](administration.md#the-delivery-record).
