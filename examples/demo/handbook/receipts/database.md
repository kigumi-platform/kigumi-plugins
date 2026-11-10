# Database space

```d2
queue: Payments queue {shape: queue}
receipts: receipts service
db: receipts-db {shape: cylinder}
archive: Archive (7 years) {shape: stored_data}
queue -> receipts: reads
receipts -> db: writes
db -> archive: nightly copy
```

| Used | What to do |
|---|---|
| Under 80% | Nothing |
| 80% to 90% | Remove receipts older than seven years |
| Over 90% | Grow the volume, then remove old receipts |

> [!CAUTION]
> Never remove receipts younger than seven years: the law requires them.[^law]

[^law]: Seven years is the longest any of our countries asks for.

Back to the [runbook](README.md).
