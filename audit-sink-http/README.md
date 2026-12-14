# audit-sink-http

Keeps a copy of core's [audit log](../../kigumi/docs/operations.md#audit-sinks) in a log service over HTTP, away from the host core runs on:

- any endpoint that takes JSON lines (`jsonl`);
- Splunk, through its HTTP Event Collector (`splunk-hec`);
- Elasticsearch or OpenSearch, through `_bulk` (`elastic-bulk`);
- Datadog, through its logs intake (`datadog`).

It provides `audit-sink.v1`. Core sends it events only when `audit.sinks` names it.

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
    - plugin: audit-sink-http
      maxDelay: 30m
```

## What it sends

Each event goes as the line core wrote, unchanged, so its hash still matches:

- `jsonl`: one event per line, `Content-Type: application/x-ndjson`.
- `splunk-hec`: one HEC event per audit event, with `time` the event's, `host` the core instance, `source` from `service`, `sourcetype` `kigumi:audit`, and `index` when set. An answer with a `code` other than 0 is a failure.
- `elastic-bulk`: a `create` of each event in `index`, with the event's `id` as `_id`, so an event sent twice is indexed once: a `409` for it counts as taken. Any other failed item fails the batch.
- `datadog`: one log per event, `ddsource: kigumi`, the event as `message` (Datadog parses it), tags `audit_type` and `outcome`.

## Delivery

- The plugin answers core only once the service answered `2xx`. Anything else, and core sends the same events again later, until the service takes them: nothing is skipped. Events may arrive twice after a failure; deduplicate on the event's `id`, as `elastic-bulk` does.
- Redirects are not followed, since they would carry the credential elsewhere.
- The credential is read from `tokenFile` for each send: replace the file to rotate it, with no restart.
- `url` must be `https`, except to a loopback address, such as a collector agent on the same host.
- The health condition `SinkReachable` says whether the last send went through and whether the endpoint can be reached; see it with `kigumi status`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `url` | | Where events are posted: `https`, or `http` to a loopback address only. For `splunk-hec` the collector's `/services/collector/event`, for `elastic-bulk` the cluster's `/_bulk`, for `datadog` the intake's `/api/v2/logs`, such as `https://http-intake.logs.datadoghq.eu/api/v2/logs` |
| `format` | `jsonl` | `jsonl`, `splunk-hec`, `elastic-bulk` or `datadog` |
| `tokenFile` | | A file holding the credential, such as a mounted secret, read for each send. Sent as `Authorization: Bearer` (`jsonl`), `Authorization: Splunk` (`splunk-hec`), `Authorization: ApiKey` (`elastic-bulk`) or `DD-API-KEY` (`datadog`). Unset, none is sent |
| `index` | | For `elastic-bulk` the index events go in (default `kigumi-audit`); for `splunk-hec` an index the token may write to (default the token's) |
| `service` | `kigumi` | For `splunk-hec` the `source`, for `datadog` the `service` events are filed under |
| `caFile` | | A PEM file of the certificate authorities to trust for the endpoint, such as a private CA; default the system's |
| `timeoutSeconds` | `30` | How long a send may take, 1 to 120 |

## Development

```sh
make build
make test
```
