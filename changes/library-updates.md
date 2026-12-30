### Security

- **All plugins:** update OpenTelemetry, which sends traces. A malformed header for the trace exporter could end up in the log, with the credentials in it.
- **diagram-d2:** update brotli, which could stop on malformed compressed data.
