# audit-sink-syslog

Sends a copy of [kigumi's audit log](../../kigumi/docs/operations/audit-sinks.md) to a syslog server, such as rsyslog, syslog-ng or a SIEM's collector, away from the host kigumi runs on.

## Quick start

```yaml
plugins:
  - name: audit-sink-syslog
    run: ./kigumi-plugins/audit-sink-syslog/bin/audit-sink-syslog
    config:
      address: logs.example.com:6514
      caFile: /etc/kigumi/syslog-ca.pem
      certFile: /run/secrets/syslog-client.pem    # when the server asks for client certificates
      keyFile: /run/secrets/syslog-client.key
audit:
  sinks:
    - plugin: audit-sink-syslog      # without this, the plugin gets no events
```

Then check that events arrive: `kigumi status` shows the condition `SinkReachable`. It is true when the last batch was written and the server can be reached.

## What it sends

One [RFC 5424](https://www.rfc-editor.org/rfc/rfc5424) message per event, framed by octet counting ([RFC 5425](https://www.rfc-editor.org/rfc/rfc5425)):

```
<107>1 2026-12-14T04:57:18.284966Z kigumi-0 kigumi - core.permission.check - {"schemaVersion":1,...}
```

| Part | Value |
|---|---|
| PRI | `facility`, and the event's severity |
| TIMESTAMP | The event's time, in UTC |
| HOSTNAME | The kigumi instance (`audit.instance`) |
| APP-NAME | `appName` |
| MSGID | The event's type, or `-` if it has more than 32 characters. The message always has the type. |
| MSG | The event |

Severities become syslog's: `info` 6, `low` 5, `medium` 4, `high` 3 and `critical` 2.

### Which schema?

- **`schema: kigumi`,** the default, sends each event exactly as kigumi wrote it. `kigumi audit verify` checks the copy from its hashes and checkpoints. Use this for an archive.
- **`schema: ocsf`** sends [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) events, for SIEMs and data lakes. Each holds the original whole under `unmapped.kigumi`, which `kigumi audit verify` can still check.

[Sending to a SIEM](../../kigumi/docs/operations/audit-sinks.md#sending-to-a-siem) has the settings for each product.

An OCSF event is about twice as long. Make sure the server takes messages of that size, such as with rsyslog's `$MaxMessageSize`.

## Connection

- **TLS 1.2 or later** by default.
- **`tcp`** works only to the same host, such as a local rsyslog that forwards over TLS. Any other address is refused.
- **UDP isn't supported,** because it loses messages without a sign.
- **To renew the client certificate,** replace the files. They are read at each new connection, so no restart is needed.

## Can events get lost?

Syslog has no acknowledgement. A batch counts as taken once it is written to a connection that is still open. If the server crashes right after, it can lose events.

The plugin lowers that risk. Before it writes, it checks that the server hasn't closed the connection. It also watches a new connection for a moment, because a server can refuse the client certificate after the handshake.

On any error it drops the connection, and kigumi sends the batch again on a new one. Events can then arrive twice. Deduplicate on the event's `id`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `address` | required | The syslog server, as `host:port`. |
| `transport` | `tls` | `tls`, or `tcp` to a loopback address only. |
| `caFile` | the system's | A PEM file of the certificate authorities to trust for the server. |
| `certFile` | | A PEM client certificate, for a server that asks for one (mutual TLS). Needs `keyFile`. |
| `keyFile` | | The PEM key of `certFile`, such as a mounted secret. |
| `serverName` | the host of `address` | The name the server's certificate must have. |
| `facility` | `audit` | The syslog facility: `audit` (13), `authpriv`, `local0` to `local7`, or another of RFC 5424's names. |
| `appName` | `kigumi` | APP-NAME of the messages, at most 48 printable characters. |
| `schema` | `kigumi` | `kigumi`: events as kigumi wrote them. `ocsf`: [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) 1.1.0 events. See [Which schema?](#which-schema). |
| `timeoutSeconds` | `30` | How long connecting and sending a batch may take, 1 to 120. |

## Development

```sh
make build
make test
```
