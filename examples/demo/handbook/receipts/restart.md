# Restart the service

Restarting rolls the replicas one at a time, so receipts keep being written.

## From kigumi

Open the service in the catalog, then **Workflows**, then **Restart a service**. The run shows on the service's page.

## By hand

```sh
kubectl -n payments rollout restart deployment/receipts
kubectl -n payments rollout status deployment/receipts
```

## Afterwards

Check that new receipts arrive. If they do not, go back to the [runbook](README.md#when-receipts-stop-arriving).
