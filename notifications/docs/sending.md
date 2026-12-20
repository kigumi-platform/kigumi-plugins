# Sending notifications

For plugin authors. A plugin sends people notifications with `notify.v1` ([contract](../../../kigumi/spec/capabilities/notify.v1/openapi.yml)); the hub decides where each goes ([routing](routing.md)). [auth-token](../../auth-token) and [workflow-dagu](../../workflow-dagu#notifications) are senders to read.

## Declare your topics

A plugin sends only on topics its manifest declares, and lists `notify.v1` as optional, so it runs without notifications installed:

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

Make a topic `required` only when ignoring it is a risk, such as a leaked credential: it reaches everyone it names, on every channel, whatever they chose, and only a silence for everyone holds it back.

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

`202 {"recipients": 2}` once every inbox has it; other channels follow in the background.

| Field | Required | Rules |
|---|---|---|
| `to` | Yes | 1 to 100 users (`user:<ns>/<name>`) and groups (`group:<ns>/<name>`). Groups count by their direct members, at most `maxRecipients` people in all |
| `topic` | Yes | One your manifest declares |
| `title` | Yes | Plain text, up to 120 characters; the email subject |
| `body` | No | Plain text, up to 2000 characters |
| `link` | No | A path on kigumi, such as `/reports/42`, up to 512 characters; never another site |
| `severity` | No | `info` (the default), `warning` or `danger` |
| `dedupeKey` | No | Up to 200 characters. A notification with the same sender, topic and key replaces the earlier one in each inbox, unread again |
| `labels` | No | Up to 10, keys lower-case (`entity`, `env`, `team.name`), values up to 200 characters. People silence on them, and the delivery record shows them |
| `timestamps` | No | Up to 10 named times (RFC 3339), written into `title` and `body` in each reader's zone. Names start with a lower-case letter, then letters and digits |

Everything is plain text: no markup reaches an inbox or a mailbox.

## Times in the text

Don't format a time into the text yourself: you don't know each reader's zone. Send it in `timestamps` and write its name in braces:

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

- `{name}` writes the date, time and zone; `{name|date}` the date alone.
- A person's zone is the one they chose, else their User's `spec.profile.timezone`, else kigumi.yml's `timezone`. A group as a whole reads its Group's zone. See [time zones](../../../kigumi/docs/time-zones.md).
- Inboxes write the times when they are read, so a person who changes zone sees the new one. Email and webhooks write them when sent; webhooks also get `timestamps` in UTC.
- A name not in `timestamps` stays as written.

## Answers

| Status | Code | Means |
|---|---|---|
| `202` | | Sent |
| `400` | `bad_request` | A field breaks the rules above, or a group the catalog does not have |
| `400` | `unknown_topic` | Your manifest does not declare the topic |
| `403` | `forbidden` | Not a plugin's token |
| `413` | `too_many_recipients` | More than `maxRecipients` people |
| `429` | `rate_limited` | Past `sendsPerMinute`; wait `Retry-After` |
| `503` | `unavailable` | The catalog or core cannot be asked now, or, for up to two minutes after the plugin starts, the catalog has not read every source; try again after `Retry-After` |

## Good senders

- **Skip quietly without it.** Send nothing when `notify.v1` is not installed (`GET /_kigumi/providers/notify.v1` lists none), and never fail your own work because a notification could not be sent.
- **Send in the background.** Do not make a user wait for a notification.
- **Try again on `503` and `429`,** after `Retry-After`, for a few minutes in all: just after kigumi starts, sends wait until the catalog has read every source. Keep your `dedupeKey`, so a notification is never shown twice.
- **Name people and groups, not addresses.** The hub finds addresses and channels, and people choose.
- **Use `dedupeKey` for anything repeated,** such as a daily reminder, so inboxes do not fill.
- **Label what people would silence on,** such as the entity it is about and its environment. Keep values stable: a label that changes every time cannot be silenced.
- **Pick severity for the reader:** `warning` when they should act soon, `danger` when something is wrong now.
