# Getting started

## Take a payment

```sh
curl -X POST https://payments.example.com/payments \
  -H "Authorization: Bearer $TOKEN" \
  -d '{"amount": 1200, "currency": "EUR", "card": "tok_visa"}'
```

The answer holds the payment's `id`. Keep it to refund the payment later.

## Refund it

```sh
curl -X POST https://payments.example.com/payments/$ID/refunds -H "Authorization: Bearer $TOKEN"
```

Next: [what can go wrong](reference/errors.md).
