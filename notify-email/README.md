# notify-email

kigumi's email channel. With it installed, the [notifications](../notifications/README.md) hub sends notifications by email, over SMTP: to people for what is sent to them by name (opt-in per topic, or on by default with the hub's `personalEmail`), to everyone for required topics such as a leaked API token, and to groups that turn email on, at the group's own address.

## What it does and does not do

- Provides `notify-channel.v1` ([contract](../../kigumi/spec/capabilities/notify-channel.v1/openapi.yml)) as the channel `email`. The hub decides who gets what, and the address: a person's or group's `profile.email` in the catalog. This plugin only sends.
- Plain text, never HTML: a notification cannot carry markup or tracking into a mailbox. The subject is the title, after `subjectPrefix` and `Warning:` or `Urgent:` for those severities; the body has the text, a link to kigumi, and why it came (sent to you, or to a group). Control characters are taken out of every header, so a title cannot add headers or recipients.
- Each email says it is automatic (`Auto-Submitted: auto-generated`), so out-of-office replies stay away. Its `Message-ID` is the delivery's.
- Shows what it sends: the hub's **Deliveries** page asks it (`preview`) for each email as sent, From, To, Subject and text, without sending anything.
- Sends once: a delivery the hub tries again after a lost answer is not sent again. Sent deliveries are remembered for a week in `sent.json` in its data directory (mode 0600).
- What the mail server refuses for good (a `5xx` to the recipient or the message) is `422`, and the hub does not try it again. Anything else (the server down or busy, a `4xx`, signing in failing) is `503`, and the hub tries again later, with backoff. Past `sendsPerMinute`, `429` with `Retry-After`.
- TLS by default: `starttls` refuses a server that cannot upgrade, and certificates are checked. Unencrypted mail (`tls: none`) goes only to a server on the same host, and never with a password. The password is read from a file and never logged.
- Not a mailing list: no HTML, attachments, digests or unsubscribe links. People choose what reaches them under **Notifications → Preferences** in kigumi.

## Quick start

```yaml
plugins:
  - name: notifications
    run: ./kigumi-plugins/notifications/bin/notifications
  - name: notify-email
    run: ./kigumi-plugins/notify-email/bin/notify-email
    config:
      from: kigumi <kigumi@example.com>
      smtp:
        host: smtp.example.com
        username: kigumi
        passwordFile: /run/secrets/smtp-password
```

## Configuration

| Key | Default | Description |
|---|---|---|
| `from` | — | Who the emails are from, such as `kigumi <kigumi@example.com>`. Required. |
| `subjectPrefix` | `[kigumi]` | Put before each subject, so people can filter the emails; empty for none. |
| `smtp` | — | The mail server: `host` (required), `port` (`587`), `tls` (`starttls`, `tls` for TLS from the start as on port 465, or `none`), and `username` with `passwordFile`, a file holding the password. |
| `timeout` | `30s` | The longest one email may take to hand to the mail server, as a Go duration from `1s` to `5m`. |
| `sendsPerMinute` | `60` | How many emails it sends a minute, in bursts of as many (1 to 6000); the hub tries the rest again later. |

Until it is configured, deliveries are `503` and the hub keeps them for later.

## Metrics

The plugin serves [the SDK's metrics](../sdk/README.md#the-sdks-metrics) at `GET /_kigumi/metrics`, and no metrics of its own. Among them, as every notify-channel.v1 channel does, `notify_channel_deliveries_total` counts each delivery by result (`sent`, `duplicate`, `rate_limited`, `retry`, `rejected`) and `notify_channel_send_duration_seconds` how long sending to the mail server takes.

## Development

```sh
make build
make test
```
