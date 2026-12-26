# Sending notifications

For plugin authors. Your plugin says what happened and to whom, and the notifications plugin [decides where it goes](routing.md). Two plugins to learn from are [auth-token](../../auth-token/README.md) and [workflow-dagu](../../workflow-dagu/README.md#notifications).

## Declare your topics

You can send only on topics in your manifest. List `notify.v1` as optional, so your plugin also runs without notifications:

```yaml
optional: [notify.v1]
notifications:
  - id: report-ready            # lower-case letters, digits and -
    title: Report ready         # up to 60 characters, shown in people's preferences
    description: A report you asked for is ready
  - id: credentials-leaked
    title: Credentials leaked
    description: Credentials of yours were found where others can see them
    required: true              # nobody can turn it off
```

**Use `required` only when ignoring it is a risk,** such as for a leaked credential. It then reaches everyone it names, on every channel, whatever they chose.

## Send

`POST {KIGUMI_CORE}/_kigumi/cap/notify.v1/notifications` with your plugin token:

```json
{
  "to": ["user:default/alice", "group:default/dev"],
  "topic": "report-ready",
  "title": "Your report \"Q3 costs\" is ready",
  "body": "It covers July to September.",
  "link": "/reports/42",
  "severity": "info",
  "dedupeKey": "report-42",
  "labels": {"entity": "component:default/receipts", "env": "prod"}
}
```

The answer is `202 {"recipients": 2}` once every inbox has it. Other channels follow in the background.

| Field | Required | Rules |
|---|---|---|
| `to` | Yes | 1 to 100 users (`user:default/<name>`) and groups (`group:<ns>/<name>`). |
| `topic` | Yes | One from your manifest. |
| `title` | Yes | One line, up to 120 characters. It is also the email's subject. |
| `body` | No | Up to 2000 characters. |
| `link` | No | A path on kigumi, such as `/reports/42`, up to 512 characters. Never another site. |
| `severity` | No | `info` (the default), `warning` or `danger`. |
| `dedupeKey` | No | Up to 200 characters. A new one with the same sender, topic and key replaces the earlier one in each inbox, unread again. |
| `labels` | No | Up to 10. Keys are lower-case, such as `env` or `team.name`. Values have up to 200 characters. |
| `timestamps` | No | Up to 10 [times to show in the text](#times-in-the-text). |

- **Text is plain text.** Markup isn't rendered anywhere.
- **Groups count by their direct members.** While the catalog is down, a group you sent to before goes to the members it last had. All recipients together can be at most `maxRecipients` people.
- **Labels** are what people can silence on. The delivery record shows them.

The [contract](../../../kigumi/spec/capabilities/notify.v1/openapi.yml) has every field.

## Times in the text

Don't write a time into the text yourself, because each reader has their own time zone. Send it in `timestamps`, and put its name in braces:

```json
{
  "title": "Your token expires {expires|date}",
  "body": "It stops working at {expires}.",
  "timestamps": {"expires": "2027-01-18T23:30:00Z"}
}
```

| Reader | Reads |
|---|---|
| Alice, zone Asia/Tokyo | Your token expires Jan 19, 2027 — It stops working at Jan 19, 2027, 08:30 JST. |
| Bob, zone Europe/Berlin | Your token expires Jan 19, 2027 — It stops working at Jan 19, 2027, 00:30 CET. |
| A group's email, zone America/New_York | Your token expires Jan 18, 2027 — It stops working at Jan 18, 2027, 18:30 EST. |

- **`{name}`** writes the date, time and zone. **`{name|date}`** writes only the date.
- **Times** are RFC 3339. **Names** start with a lower-case letter, then have letters and digits.
- **A name you didn't send** stays as written.
- **The zone** is the one the person chose, else the one in their catalog profile, else kigumi's. Email and webhooks to a group use the group's. See [Time zones](../../../kigumi/docs/time-zones.md).
- **Inboxes** write the time when it is read, so it follows a person who changes zone. Email and webhooks write it when sent. Webhooks also get `timestamps` in UTC.

## Answers

| Status | Code | Means |
|---|---|---|
| `202` | | Sent. |
| `400` | `bad_request` | A field breaks a rule, or the catalog doesn't have the group. |
| `400` | `unknown_topic` | Your manifest doesn't declare the topic. |
| `403` | `forbidden` | It isn't a plugin's token. |
| `413` | `too_many_recipients` | More than `maxRecipients` people. |
| `429` | `rate_limited` | More than `sendsPerMinute`. Try again after `Retry-After`. |
| `503` | `unavailable` | kigumi or the catalog can't answer now, or is [still starting](routing.md#while-kigumi-starts). Try again after `Retry-After`. |

## Good senders

- **Work without notifications.** Send nothing if `GET /_kigumi/providers/notify.v1` lists no provider. Never fail your own work because a notification couldn't be sent.
- **Send in the background.** Don't make a user wait for it.
- **Try again on `503` and `429`,** after `Retry-After`, for a few minutes. Keep the same `dedupeKey`, so nobody sees it twice.
- **Name people and groups, not addresses.** People choose how they are reached.
- **Set a `dedupeKey` for anything repeated,** such as a daily reminder.
- **Add labels people would silence on,** such as the entity and its environment. A value that changes every time is no use for that.
- **Pick the severity for the reader:** `warning` if they should act soon, `danger` if something is wrong now.
