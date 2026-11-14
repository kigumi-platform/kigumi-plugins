# notifications

kigumi's notifications hub. Other plugins send people notifications through it, such as that an API token of theirs expires soon, and it routes each one to the person's channels. Its own channel is the kigumi inbox: the bell in the shell's header (`inbox.v1`) and the **Notifications** page in the user menu.

## What it does and does not do

- Plugins send with `notify.v1` ([contract](../../kigumi/spec/capabilities/notify.v1/openapi.yml)): `POST /_kigumi/cap/notify.v1/notifications` with their plugin token and `{"to","topic","title","body","link","severity","dedupeKey"}`. A plugin sends only on the topics its manifest declares (`notifications`); core names the sender, so no plugin sends on another's topics. Anything else is refused: `403` without a sending plugin, `400 unknown_topic` for a topic the sender does not declare.
- `to` names users (`user:default/alice`) and groups (`group:default/dev`). A group goes to its members as the catalog has them when it is sent, each person once; someone named and in a group counts as named. Service accounts get no notifications. Groups need a catalog (`catalog.v1`): without one, or for a group it does not have, the send is `400`.
- Notifications are plain text, never markup, and a `link` is a path on kigumi (`/tokens/`), never another site, so a notification cannot send anyone elsewhere. A notification with the same sender, topic and `dedupeKey` as one a person has replaces it, unread again, so reminders do not pile up.
- Each person sees only their own notifications, on the page and through the bell; nobody, administrators included, reads another's. Guests and service accounts have none.
- Each send is logged with `audit=true`: the sender, topic, `to`, how many people it reached and the `dedupeKey`.
- A plugin may send `sendsPerMinute` a minute, in bursts of as many; past that, `429` with `Retry-After`. At most `maxRecipients` people per notification (`413`).

## How notifications are routed

The plugin is a hub: senders say what happened and to whom, and the hub decides where it goes. Senders never name a channel, so channels come and go without any sender changing. kigumi's inbox is one channel among others.

**Sent to a group** (`to: group:default/dev`). The group's catalog entity says where its notifications go; its owners change that by changing the entity.

| Channel | The group's setting | Who gets it | Each member may override |
|---|---|---|---|
| Inbox | On unless the group turns it off; optionally only some topics or severities | Each direct member, in their own inbox | Yes, for themselves: their copy off when the group has it on, or on when the group has it off, for that group and optionally per topic |
| Email | Off unless the group turns it on; it goes to the group's `profile.email`; optionally only some topics or severities | The group's mailbox, once | No: it is the team's mailbox |
| Webhook | Off unless the group names a destination, whose URL and secret are in the webhook plugin's config, never in the catalog; optionally only some topics or severities | That endpoint, once | No |

**Sent to a person** (`to: user:default/alice`)

| Channel | Who gets it | The person may override |
|---|---|---|
| Inbox | Their inbox | Yes: any topic off, but required ones |
| Email | Nobody, unless they opt in | Yes: opt in per topic |
| Webhook | Nobody | — |

Everywhere:

- A topic its sender declares `required`, such as a leaked API token, ignores overrides: it reaches the person's inbox, and their own email.
- A person can be reached more than one way: named directly, through a group, or through two groups. They still get one copy in their inbox, kept if any of those ways would deliver it. Its `reason` says why it reached them: `{"type":"direct"}` when named, `{"type":"group","ref":"group:default/dev"}` through a group. More types (such as an entity's owner, or someone watching it) can come later without a change to the field.
- A group reaches only its direct members, not the members of groups nested under it, plus its own email and webhook. A sender that wants several groups names each of them.
- The hub records each delivery on each channel and whether it worked. Email and webhook deliveries that fail are retried in the background, with backoff, a configurable number of times; sending never waits for them.

**Today** only the inbox row is built, and on for everyone. Group settings, overrides, email, webhooks and the delivery record come next, each without a change to senders or to `notify.v1`.

The inboxes are in `inboxes.json` in its data directory (mode 0600), each at most `maxPerUser` notifications, kept `retentionDays`. A file that cannot be read is moved to `inboxes.json.corrupt` and the plugin starts empty. One kigumi replica keeps them; several need a shared store, which is not there yet.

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

## API

Its pages call `/api/notifications/notifications` ([openapi.yml](openapi.yml)): the caller's notifications, marking them read and dismissing them.
