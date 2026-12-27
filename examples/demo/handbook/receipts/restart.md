# Restart the service

Restarting rolls the replicas one at a time, so receipts keep being written.

```mermaid
flowchart TB
    start(["Restart"]):::user --> new("Start a new replica"):::workflow
    new --> ready{"Ready?"}:::core
    ready -- "yes" --> stop("Stop an old replica"):::workflow
    ready -- "no, 5 min" --> fail(["Rollout failed"]):::bad
    stop --> more{"Old ones left?"}:::core
    more -- "yes" --> new
    more -- "no" --> done(["Done"]):::ok

    classDef user fill:#0ea5e91f,stroke:#0ea5e9,stroke-width:1.5px
    classDef core fill:#3b82f62e,stroke:#3b82f6,stroke-width:2px
    classDef workflow fill:#16a34a1f,stroke:#16a34a,stroke-width:1.5px
    classDef ok fill:#16a34a2e,stroke:#16a34a,stroke-width:1.5px
    classDef bad fill:#dc26262e,stroke:#dc2626,stroke-width:1.5px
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
