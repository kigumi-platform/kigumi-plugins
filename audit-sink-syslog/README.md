# audit-sink-syslog

Keeps a copy of core's [audit log](../../kigumi/docs/operations.md#audit-sinks) on a syslog server, such as rsyslog, syslog-ng or a SIEM's collector, away from the host core runs on.

It provides `audit-sink.v1`. Core sends it events only when `audit.sinks` names it.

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
    - plugin: audit-sink-syslog
```

## What it sends

One [RFC 5424](https://www.rfc-editor.org/rfc/rfc5424) message per event, framed by octet counting ([RFC 5425](https://www.rfc-editor.org/rfc/rfc5425)):

```
<107>1 2026-12-14T04:57:18.284966Z kigumi-0 kigumi - core.permission.check - {"schemaVersion":"1.0",...}
```

- **PRI:** `facility` and the event's severity: `info` 6, `low` 5, `medium` 4, `high` 3, `critical` 2.
- **TIMESTAMP:** the event's time, UTC.
- **HOSTNAME:** the core instance (`audit.instance`).
- **MSGID:** the event's type.
- **MSG:** the event as core wrote it, unchanged, so its hash still matches. With `schema: ocsf`, an [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) event holding it whole under `unmapped.kigumi`; it is about twice as long, so allow for it in the server's message size, such as rsyslog's `$MaxMessageSize`. For Sentinel, see [Sending to a SIEM](../../kigumi/docs/operations.md#sending-to-a-siem).

## Delivery

- **Transport:** TLS 1.2 or later by default. `tcp` is for a relay on the same host only, such as a local rsyslog that forwards over TLS; any other address is refused. UDP is not offered: it loses messages without saying so.
- **Taken:** syslog has no acknowledgement. A batch counts as taken once the server's TCP stack took it. Before writing, the plugin makes sure the server has not closed the connection. A new connection is watched briefly first, so a server that refuses the client certificate after the handshake is seen. On any error the connection is dropped, and core sends the batch again on a new one. Events may arrive twice after a failure; deduplicate on the event's `id`.
- **Certificates:** `certFile` and `keyFile` are read at each new connection, so a renewed certificate is used without a restart.
- **Health:** the condition `SinkReachable` says whether the last batch was written and whether the server can be reached; see it with `kigumi status`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `address` | | The syslog server, `host:port`, such as `logs.example.com:6514` |
| `transport` | `tls` | `tls` ([RFC 5425](https://www.rfc-editor.org/rfc/rfc5425)), or `tcp` to a loopback address only |
| `caFile` | | A PEM file of the certificate authorities to trust for the server; default the system's |
| `certFile` | | A PEM client certificate, for a server that asks for one (mutual TLS); with `keyFile` |
| `keyFile` | | The PEM key of `certFile`, such as a mounted secret |
| `serverName` | | The name the server's certificate must hold; default the host of `address` |
| `facility` | `audit` | The syslog facility, by name: `audit` (13), `authpriv`, `local0` to `local7`, or another of RFC 5424's |
| `appName` | `kigumi` | APP-NAME of the messages, at most 48 printable characters |
| `schema` | `kigumi` | `kigumi`: events as core wrote them, whose hashes and checkpoints `kigumi audit verify` checks; `ocsf`: [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) 1.1.0 events, for SIEMs and data lakes that take OCSF, each with the event as core wrote it under `unmapped.kigumi` |
| `timeoutSeconds` | `30` | How long connecting and sending a batch may take, 1 to 120 |

## Development

```sh
make build
make test
```
