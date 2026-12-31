# Using notifications

The bell in the top bar shows how many unread notifications you have, and the latest ones. **See all notifications** opens your inbox.

| You want to | Go to |
|---|---|
| Choose what reaches you, and how | [Preferences](#preferences) |
| Stop some notifications for a while | [Silences](#silences) |
| See whether an email was sent | [Deliveries](#deliveries) |
| Change where your team's notifications go | [Notification policies](routing.md#notification-policies) |

Administrators have the same pages for everyone: see [Administration](administration.md).

## The inbox

Nobody else can read your inbox, administrators included.

Unread notifications come first, the most severe on top. Read ones follow, greyed out. Each notification has:

- **A dot,** filled while unread: blue for info, amber for warning, red for danger. A warning or danger keeps a ring once read. Hover over it to see which.
- **A title.** If it links to a page, clicking it opens the page and marks the notification read. Open it in a new tab to keep it unread.
- **Where it came from:** the time, topic and plugin, and the group if it reached you through one.
- **Actions:** **Mark read**, [**Silence**](#silence-one-like-this), and **Dismiss** to remove it.

You can filter by status, severity, sender, topic and recipient, and search. The filters stay in the address, so you can bookmark a filtered inbox.

**Notifications don't stay forever.** By default your inbox keeps them for 90 days, read or not, and at most the newest 500. A repeated one, such as a daily reminder, replaces the earlier copy and is unread again.

The bell updates at once when something new arrives. It also checks every minute while the page is open, and when you come back to the tab.

## Preferences

Open **Notifications → Preferences**.

### Pop-ups

New notifications can pop up while kigumi is open: urgent ones only (danger, the default), all, or none.

You can also turn on desktop notifications there, for each browser. The same notifications then show on your desktop while kigumi is open but in the background.

### Topics

Choose for each topic whether it reaches your inbox and, if email is installed, your email.

- **Email is only for what is sent to you by name.** It goes to the address in your catalog profile. What reaches you through a group goes to the group's own address, if it has one.
- **Required topics always reach you,** such as a leaked API token.

### From your groups

Choose for each of your groups whether you get a copy of what is sent to it: for everything, or per topic. Until you choose, the group's own setting applies. A topic you turned off under **Topics** is off here too.

### Your groups' routing

This shows where each group's notifications go, and what is let through. It is read-only: change it in the group's [NotificationPolicy](routing.md#notification-policies), which the card links to. A group without one has your administrator's defaults. A card also shows problems, such as a route to a webhook the group may not use.

## Silences

A silence holds back matching notifications for a while, for example during maintenance or a holiday. It is like a silence in [Alertmanager](https://prometheus.io/docs/alerting/latest/alertmanager/#silences).

Every silence needs a reason and an end, at most 90 days away. It starts now, or at a time you choose. You can [change it](#change-end-or-repeat-a-silence) or end it sooner.

### Silence one like this

Select **Silence** on a notification. The new silence matches everything about it: its plugin, topic, severity, group and labels.

That is narrow on purpose. A more severe notification on the same topic still comes, and so does one that reaches you another way. Remove matchers to hold back more.

It holds back every copy, the email too. To stop only the emails, add the matcher Channel is `email`.

### Whose it is: For

| For | Holds back | Who can see it | Who can change and end it |
|---|---|---|---|
| Just me | What would reach you | You | You |
| A group of yours | What reaches the group: members' copies, its email and its destinations | Its members | Its members who may silence for it |
| A person (administrators) | What would reach them | They | They |
| Everyone (administrators) | Anything | Everyone | Administrators |

Administrators can see, change and end all of them.

**Required topics get through,** except with a silence for everyone.

You can silence for a group you are in if you have `notifications.groups.manage`. The starter policies give it to everyone. Only administrators make [silences for others](administration.md#silences).

### What it matches: matchers

All matchers of a silence must match.

| Field | Matches | Such as |
|---|---|---|
| Plugin | The plugin that sent it | `auth-token` |
| Topic | Its topic | `token-expiring` |
| Severity | `info`, `warning` or `danger` | `warning` |
| Channel | Where the copy goes: `inbox`, `email`, `webhook` | `email` |
| Recipient | Who gets the copy | `user:default/bob` |
| Through group | The group it came through | `group:default/dev` |
| Label | A label the sender added, by key | `entity` = `component:default/receipts` |

| Operator | Means |
|---|---|
| is (`=`) | Exactly this value |
| is not (`!=`) | Anything but this value |
| matches (`=~`) | The whole value matches this regular expression |
| does not match (`!~`) | It doesn't |

Regular expressions ([RE2 syntax](https://github.com/google/re2/wiki/Syntax)) must match the whole value, so `token` matches only `token`:

| Matcher | Holds back |
|---|---|
| topic matches `token-.*` | Every topic that starts with `token-` |
| severity matches `info\|warning` | Everything but danger |
| label `env` does not match `prod.*` | Everything whose `env` doesn't start with `prod` |
| channel is `email` | The emails. The inbox copies still come. |

**Recipient** picks out some people within a silence for a group or for everyone, such as someone who has left. It isn't offered for a silence that is just for you.

### Change, end or repeat a silence

| Select | To |
|---|---|
| **Edit** | Change when it ends, why, and what it mutes. Before it starts, also when it starts. |
| **End** | Let matching notifications through again, from now |
| **Silence again**, under **Past silences** | Make a new one like it. Nothing is muted until you save the form. |

- **The 90 days count from your change,** so you can keep extending a silence that is still needed.
- **What an active silence mutes** can change too. That silence then ends and a new one takes over at once, so past silences show what was muted when.
- **Whom it is for** can't change. Make a new one instead.
- **When two people edit one at once,** the second is asked to reload, so that nobody's change is lost.

### How silences behave

- **Others are told.** Members hear about a silence for their group, and a person about one an administrator made for them: who made it, until when, what it holds back and why. They hear about changes too. The group's own channels get it too.
- **Nobody is told** about a silence just for yourself, or for everyone.
- **You can turn that notice off.** Its topic is **Silence made for you or your group**.
- **Another way in stays open.** If a notification reaches you in two ways and one is silenced, you still get it.
- **What was held back** is listed as **Silenced** in [Deliveries](#deliveries), with the silence's name.
- **Past silences** stay listed for a week by default.
- **Making, changing and ending a silence is logged.**

## Deliveries

**Notifications → Deliveries** lists what went to you outside your inbox, such as emails, and inbox copies a silence held back. It also lists what went to your groups, if you may silence for them.

| Status | Means |
|---|---|
| **Sent** | The channel took it. For email, the mail server accepted it. |
| **Pending** | It waits for its first or next try. The last error shows why. |
| **Failed** | It won't be tried again: the channel refused it, or every try failed. |
| **Silenced** | A silence or a group's mute held it back. |

- **Hover over the status** for the number of tries and the last error.
- **Details** shows the message as it was sent. **More details** in it shows the rest, such as why it was sent and the mail server's reply.
- **Try again** sends a failed one again, with all its tries. See [Retries](administration.md#retries).
