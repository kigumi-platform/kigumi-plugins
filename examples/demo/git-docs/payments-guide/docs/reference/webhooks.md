# Webhooks

The API calls your endpoint when a payment settles or fails.

```json
{"type": "payment.failed", "payment": "pay_123", "code": "card_declined"}
```

!!! tip
    Check the signature in the `Payments-Signature` header before you trust the body.

Answer with any 2xx within ten seconds, or it is sent again later. The codes are those of [Errors](errors.md).
