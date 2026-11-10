# Webhooks

The API calls your endpoint when a payment settles or fails.

```mermaid
sequenceDiagram
  participant P as Payments API
  participant Y as Your endpoint
  P->>Y: POST payment.failed (signed)
  Y->>Y: Check Payments-Signature
  Y-->>P: 204 within 10 s
  Note over P,Y: No 2xx in time? Sent again later.
```

```json
{"type": "payment.failed", "payment": "pay_123", "code": "card_declined"}
```

!!! tip
    Check the signature in the `Payments-Signature` header before you trust the body.

Answer with any 2xx within ten seconds, or it is sent again later. The codes are those of [Errors](errors.md).
