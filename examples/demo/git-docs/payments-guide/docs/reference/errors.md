# Errors

| Code | Meaning | What to do |
|---|---|---|
| `card_declined` | The bank refused the card | Ask for another card |
| `insufficient_funds` | Not enough money on the card | Ask for another card |
| `duplicate` | The same payment was sent twice | Nothing: the first one counts |
| `unavailable` | The bank cannot be reached | Try again with the same idempotency key |

Webhooks report the same codes: see [Webhooks](webhooks.md).
