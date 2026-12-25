# audit-sink-http

Sends a copy of [kigumi's audit log](../../kigumi/docs/operations/audit-sinks.md) to a log service over HTTP, away from the host kigumi runs on.

| Service | `format` |
|---|---|
| Splunk, through its HTTP Event Collector | `splunk-hec` |
| Elasticsearch or OpenSearch, through `_bulk` | `elastic-bulk` |
| Datadog, through its logs intake | `datadog` |
| Anything that takes JSON lines | `jsonl` |

## Quick start

```yaml
plugins:
  - name: audit-sink-http
    run: ./kigumi-plugins/audit-sink-http/bin/audit-sink-http
    config:
      url: https://splunk.example.com:8088/services/collector/event
      format: splunk-hec
      tokenFile: /run/secrets/splunk-hec-token
      index: kigumi_audit
audit:
  sinks:
    - plugin: audit-sink-http      # without this, the plugin gets no events
      maxDelay: 30m
```

Then check that events arrive: `kigumi status` shows the condition `SinkReachable`. It is true when the last send worked and the service can be reached.

## Formats

| `format` | `url` | The token is sent as |
|---|---|---|
| `jsonl` | Your endpoint | `Authorization: Bearer` |
| `splunk-hec` | The collector's `/services/collector/event` | `Authorization: Splunk` |
| `elastic-bulk` | The cluster's `/_bulk` | `Authorization: ApiKey` |
| `datadog` | The intake's `/api/v2/logs`, such as `https://http-intake.logs.datadoghq.eu/api/v2/logs` | `DD-API-KEY` |

**`jsonl`** sends one event per line, as `application/x-ndjson`.

**`splunk-hec`** sends one HEC event per audit event:

| Field | Value |
|---|---|
| `time` | The event's time |
| `host` | The kigumi instance |
| `source` | `service` from the config |
| `sourcetype` | `kigumi:audit`, or `kigumi:audit:ocsf` with `schema: ocsf` |
| `index` | `index` from the config, when set |

An answer with a `code` other than 0 is a failure.

**`elastic-bulk`** creates each event in `index`, with the event's `id` as `_id`. An event sent twice is therefore stored once: a `409` for it counts as taken. Any other failed item fails the batch.

**`datadog`** sends one log per event. The event is the `message`, which Datadog parses. It has `ddsource: kigumi`, the kigumi instance as `hostname`, and the tags `audit_type` and `outcome`.

### Which schema?

- **`schema: kigumi`,** the default, sends each event exactly as kigumi wrote it. `kigumi audit verify` checks the copy from its hashes and checkpoints. Use this for an archive.
- **`schema: ocsf`** sends [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) events, for SIEMs and data lakes. Each holds the original whole under `unmapped.kigumi`, which `kigumi audit verify` can still check.

[Sending to a SIEM](../../kigumi/docs/operations/audit-sinks.md#sending-to-a-siem) has the settings for each product.

## If a send fails

Only a `2xx` answer counts as taken. After anything else, kigumi sends the same events again until the service takes them, so none is skipped.

Events can arrive twice after a failure. Deduplicate on the event's `id`, as `elastic-bulk` does.

## Security

- **HTTPS only,** except to a loopback address, such as a collector on the same host.
- **To change the token,** replace the file. It is read for each send, so no restart is needed.
- **Redirects are not followed.** They would take the token elsewhere.

## Configuration

| Key | Default | Description |
|---|---|---|
| `url` | required | Where to send events. See [Formats](#formats). |
| `format` | `jsonl` | `jsonl`, `splunk-hec`, `elastic-bulk` or `datadog`. |
| `tokenFile` | | A file with the token, on one line, such as a mounted secret. Without it, none is sent. |
| `index` | | For `elastic-bulk`, the index to write to, `kigumi-audit` by default. For `splunk-hec`, an index the token may write to, the token's own by default. |
| `schema` | `kigumi` | `kigumi`: events as kigumi wrote them. `ocsf`: [OCSF](../../kigumi/docs/audit-events.md#ocsf-output) 1.1.0 events. See [Which schema?](#which-schema). |
| `service` | `kigumi` | The `source` in Splunk, or the `service` in Datadog. |
| `caFile` | the system's | A PEM file of the certificate authorities to trust, such as a private CA. |
| `timeoutSeconds` | `30` | How long a send may take, 1 to 120. |

## Development

```sh
make build
make test
```
