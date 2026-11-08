# Receipts runbook

The [receipts service](entity:component:receipts) stores a receipt for every payment. It reads payments from the queue and writes them to [its database](entity:resource:receipts-db).

![How a receipt is made](flow.svg)

## When receipts stop arriving

1. Check the service's **Runs** tab for failed runs, and their logs.
2. If the queue is backing up, [restart the service](restart.md).
3. If the database is full, follow [Database space](database.md).

## Who to call

The `dev` team owns the service. Outside working hours, page the on-call developer.

## See also

- [kigumi plugins](doc:kigumi-system/kigumi-plugins), for how the catalog shows this service
