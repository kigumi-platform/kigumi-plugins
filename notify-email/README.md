# notify-email

Sends kigumi's [notifications](../notifications/README.md) by email, over SMTP.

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

To check that it works, open **Notifications → Deliveries** in kigumi. Each email is there with its status and the mail server's reply.

## Who gets email

The notifications plugin decides this, not this one. It sends:

- **To a person,** what is sent to them by name. They opt in per topic, unless `personalEmail` is on for everyone.
- **To everyone it concerns,** required topics such as a leaked API token.
- **To a group's own address,** if the group [routes to email](../notifications/docs/routing.md#notification-policies).

Addresses are the `profile.email` of the person or group in the catalog. People choose under **Notifications → Preferences**.

## What an email looks like

- **Subject:** `subjectPrefix`, then `Warning:` or `Urgent:` for those severities, then the title.
- **Text:** the notification, a link to kigumi, and why the reader got it.
- **Plain text only.** There is no HTML, tracking or attachment, and there are no digests or unsubscribe links.
- **Marked as automatic** (`Auto-Submitted: auto-generated`), so out-of-office replies stay away.

A title can't add headers or recipients, because control characters are removed from every header.

## Security

- **TLS by default.** With `starttls`, a mail server that can't upgrade is refused. Certificates are checked.
- **Without encryption** (`tls: none`), it sends only to a mail server on the same host, and never with a password.
- **The password** is read from a file, and never logged.

## If an email can't be sent

| What happened | The channel answers | Then |
|---|---|---|
| The mail server refuses the recipient or the message for good (`5xx`) | `422` | It has failed. |
| The mail server is down or busy, answers `4xx`, or refuses the sign-in | `503` | It is tried again later. |
| More than `sendsPerMinute` | `429` | It is tried again later. |
| The plugin isn't configured yet | `503` | It is tried again later. |

See [Retries](../notifications/docs/administration.md#retries). A retry after a lost answer isn't sent twice: the plugin remembers what it sent for a week, in its [database](../../kigumi/docs/configuration/database.md). While that's down, the plugin sends nothing and notifications wait. The `Message-ID` is the delivery's id.

The health condition `MailServerReachable` turns false when the latest email couldn't be sent.

## Configuration

| Key | Default | Description |
|---|---|---|
| `from` | required | The sender, such as `kigumi <kigumi@example.com>`. |
| `subjectPrefix` | `[kigumi]` | Put before each subject, so people can filter. Empty for none. |
| `smtp` | required | The mail server: `host`, `port`, `tls`, `username` and `passwordFile`. See below. |
| `timeout` | `30s` | How long one email may take, `1s` to `5m`. |
| `sendsPerMinute` | `60` | Emails a minute, 1 to 6000. It can send that many at once. |

In `smtp`:

- **`host`** is required.
- **`port`** is `587` by default.
- **`tls`** is `starttls` by default. Use `tls` for TLS from the start, as on port 465, or `none`.
- **`username`** and **`passwordFile`** go together. The file holds the password.

## Metrics

The plugin has no metrics of its own, only [the SDK's](../sdk/README.md#the-sdks-metrics). Two of them are about its emails: `notify_channel_deliveries_total` counts them by result (`sent`, `duplicate`, `rate_limited`, `retry`, `rejected`), and `notify_channel_send_duration_seconds` is how long the mail server takes.

## Development

```sh
make build
make test
```
