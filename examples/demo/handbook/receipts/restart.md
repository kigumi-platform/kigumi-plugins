# Restart the service

Restarting rolls the replicas one at a time, so receipts keep being written.

```mermaid
flowchart LR
  start([Restart]) --> new[Start a new replica]
  new --> ready{Ready?}
  ready -- yes --> stop[Stop an old replica]
  ready -- "no, 5 min" --> fail([Rollout failed])
  stop --> more{Old ones left?}
  more -- yes --> new
  more -- no --> done([Done])
```

## From kigumi

Open the service in the catalog, then **Workflows**, then **Restart a service**. The run shows on the service's page.

## By hand

!!! warning "In the busiest hours"
    Restart from kigumi if you can: its workflow waits for each replica to be ready.

```sh
kubectl -n payments rollout restart deployment/receipts
kubectl -n payments rollout status deployment/receipts
```

??? note "What a rollout does"
    Rollout
    :   Kubernetes starts a new replica, waits until it is ready, then stops an old one.

    Status
    :   Waits until every replica is new, or the rollout fails.

## Afterwards

Check that new receipts arrive. If they do not, go back to the [runbook](README.md#when-receipts-stop-arriving).
