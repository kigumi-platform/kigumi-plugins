# Using notifications

What everyone signed in to kigumi sees under **Notifications**: the inbox, their preferences, their silences and what was delivered to them. Administrators have the same pages for everyone, under [administration](administration.md).

## The inbox

The bell in the top bar counts unread notifications and lists the latest. It checks every minute while the page is open, and when you come back to the tab. **See all notifications** opens the inbox page.

Unread notifications come first, the most severe of them first (danger, then warning, then info), each newest first; read ones follow, greyed out, newest first. Each notification has:

- **A dot:** filled while unread, in its severity's colour (blue for info, amber for warning, red for danger). Once read, a warning or danger keeps a ring in its colour. Hover it to see which.
- **A title:** when the notification is about a page in kigumi, the title opens it and marks the notification read. Open it in a new tab to keep it unread.
- **Where it came from:** when, its topic, the plugin that sent it, and "to dev" when it reached you through a group.
- **Actions:** **Mark read**, **Silence** (see [below](#silence-one-like-this)) and **Dismiss**, which removes it from your inbox.

The filters (status, severity, sender, topic and whom it was sent to) and the search box narrow the list. They stay in the address, so a filtered inbox can be bookmarked.

A notification stays in your inbox for `retentionDays` (90 by default), read or not, and the inbox keeps the newest `maxPerUser` (500). A sender that repeats one, such as a daily reminder, replaces the earlier copy, unread again, so reminders do not pile up.

Nobody else reads your inbox, administrators included.

## Preferences

**Notifications → Preferences** has three parts.

**Topics.** Each topic plugins send on, with where it reaches you: your inbox, and your email when an email channel is installed. Email goes only for what is sent to you by name, to the address in your catalog profile; what reaches you through a group goes to the group's own address, if it has one. A topic marked **Required**, such as a leaked API token, reaches you whatever you choose.

**From your groups.** For each group you are in, whether you get an inbox copy of what is sent to the group, as the group has it unless you choose otherwise, all of it or per topic. Turning a topic off under Topics turns it off here too.

**Your groups' routing.** How what is sent to each of your groups is routed: members' inboxes, what the group receives at all (**Receives**), and its routes to the group's email and destinations such as webhooks, each with what it lets through: the group's address for email, and for a webhook its entity in the catalog, linked, where its URL is. It comes from the group's NotificationPolicy in the catalog, linked from the card, and is changed there, as code ([routing](routing.md#notification-policies)). A group without one has the defaults your administrator set. Problems, such as a route to a webhook the group may not use, show on the card.

## Silences

A silence holds back, for a while, the notifications it matches, like an [Alertmanager](https://prometheus.io/docs/alerting/latest/alertmanager/#silences) silence: for maintenance, a noisy migration, or a holiday. It ends at the time you pick, at most 90 days on, or when you end it, and needs a reason.

### Whose it is: For

**For** says whose silence it is. That sets three things: what it can hold back, who sees it and may end it, and whether it can hold back required topics.

| For | Holds back | Seen and ended by | Required topics |
|---|---|---|---|
| Just me | What would reach you | You | Never held back |
| A group of yours | What reaches the group: its members' copies, its email and destinations | Its members who may silence for it | Never held back |
| A person (administrators) | What would reach them | Them, and administrators | Never held back |
| Everyone (administrators) | Anything | Administrators | Held back, and logged with a warning |

You silence for yourself (**Just me**), or for one of your groups (**A group of yours**, then find it by name) when you may (`notifications.groups.manage`; every member without a permission plugin). Only groups you can silence for are offered; with just one, it is filled in. Silences for another person and for everyone are made under [administration](administration.md).

### What it matches: matchers

Matchers narrow what the silence holds back, within what **For** allows. All of them must match.

| Field | Matches | Such as |
|---|---|---|
| Plugin | The plugin that sent it | `auth-token` |
| Topic | Its topic | `token-expiring` |
| Severity | `info`, `warning` or `danger` | `warning` |
| Channel | Where the copy goes: `inbox`, `email`, `webhook` | `email` |
| Recipient | Who gets the copy | `user:default/bob` |
| Through group | The group it came through | `group:default/dev` |
| Label | A label the sender added, by key | `entity` = `component:default/receipts` |

Each matcher compares with an operator:

| Operator | Means |
|---|---|
| is (`=`) | Exactly this value |
| is not (`!=`) | Anything but this value |
| matches (`=~`) | A regular expression that matches the whole value |
| does not match (`!~`) | A regular expression that does not match the whole value |

Wildcards are regular expressions ([RE2 syntax](https://github.com/google/re2/wiki/Syntax)), and they match the whole value, so `token` alone matches only `token`:

| Matcher | Holds back |
|---|---|
| topic matches `token-.*` | Every topic starting with `token-` |
| severity matches `info\|warning` | Everything but danger |
| label `env` does not match `prod.*` | Everything whose `env` does not start with `prod` |
| channel is `email` | The emails, keeping the inbox copies |

**Recipient** narrows by who gets the copy, inside what **For** allows. It is not offered for a silence just for you, which covers only you anyway. Through a group, it holds back only some members' copies; for everyone, it holds back anything to one person, such as someone who has left.

### Silence one like this

**Silence** on a notification opens a new silence with a matcher for everything the notification has: its plugin, topic, severity, the group it came through and each of its labels. Unchanged, the silence is narrow: a more severe notification on the same topic, or one sent to you another way, still comes. Remove matchers to widen it. It has no **Channel** matcher, so it holds back every copy of such a notification, its email as well as its inbox copy; add Channel is `email` to stop only the emails.

### How silences behave

- A silence for a group tells its other members, in their inboxes and on the group's own channels: who made it, until when, what it holds back and why. One an administrator makes for a person tells that person. Silences just for yourself, and for everyone, tell nobody. The topic is **Silence made for you or your group**, which you can turn off like any other.
- A person reached two ways, one silenced, still gets it the other way.
- What a silence holds back is recorded as **Silenced** in [deliveries](#deliveries), naming the silence.
- Ended silences stay listed, marked Ended, for a week unless your administrator chose otherwise (`silenceHistoryDays`).
- Making and ending a silence is logged.

## Deliveries

**Notifications → Deliveries** lists what went to you and your groups outside the inbox, newest first: emails and other channels, to you by name or to a group you may change, and inbox copies a silence held back.

| Status | Means |
|---|---|
| **Sent** | The channel took it, such as the mail server accepting the email. |
| **Pending** | Not sent yet: waiting to be tried, or to be tried again, with when and the last error. |
| **Failed** | It will not be tried again: the channel refused it, or every try failed. The error says why. |
| **Silenced** | A silence held it back. |

Hover the status for how many tries it took, and the last error. The channel's reply, such as the mail server's, is under Details.

**Details** opens the message as it went out, like a mail client: subject, from, to and the text. Its **details** toggle shows the rest: the topic, why it went, severity, labels, the recipient, the channel, the tries, the server's reply, when it was recorded and its id.

**Try again** sends a failed delivery once more, with every try again.

How retries work is under [administration](administration.md#retries).
