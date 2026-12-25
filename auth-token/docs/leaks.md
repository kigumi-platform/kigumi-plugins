# When a token leaks

**Revoke it first, then find out what it did.**

## Revoke it

| You are | Do this |
|---|---|
| The owner | Revoke it on **API tokens**. The list shows each token's first characters (`kgm_7fQa…`). |
| In the group that owns the service account | Revoke it on **Service account tokens**. |
| An administrator | Paste it into **Found a leaked token?** on **API tokens** under Administration. |
| Anyone who holds it | Call [the revoke endpoint](#revoke-without-signing-in). You don't need to sign in. |

When you revoke a token, say that it leaked or may have been seen. It then ends as **Leaked** rather than **Revoked**, so the history and the audit log tell an incident from routine clean-up. In the API, that is `DELETE /api/tokens/tokens/<id>?reason=leaked`.

An administrator who pastes a token sees whose it is, who made it, and when and from where it was last used. Tokens that ended are found too, with when, why and who ended them. They are kept for `historyDays`, or `federation.historyDays` for exchanged CI tokens.

### Revoke without signing in

This is for secret scanners, and anyone who finds a token in a chat:

```sh
curl -X POST https://kigumi.example.com/api/tokens/revoke \
  -H 'Content-Type: application/json' -d '{"tokens":["kgm_..."]}'
```

```json
{"revoked": 1, "alreadyEnded": 0}
```

`alreadyEnded` counts tokens that had ended before. A token not made here counts in neither. Send up to 100 tokens per call.

Holding a token is proof enough to end it, and the call does nothing else.

## Find out what it did

Search the logs for `audit=true` with the token's id. Every revocation names who did it in `by`, which is `token holder` for the endpoint above. kigumi's request logs show what the token called.

The owner is [notified](../README.md#notifications) of a leaked token, and so is `notify.leakGroup`.

## Scan for tokens

Tokens are made to be found: a fixed `kgm_` prefix, 32 random letters and digits, and a 6-character checksum. Add this pattern to your scanner, and have its alert call the revoke endpoint. A leaked token is then dead minutes after it is pushed.

```
kgm_[0-9A-Za-z]{38}
```

**GitHub secret scanning.** Add a custom pattern, and turn on push protection to stop tokens before they land:

| Field | Value |
|---|---|
| Secret format | `kgm_[0-9A-Za-z]{38}` |
| Before secret | `\A\|[^0-9A-Za-z_]` |
| After secret | `\z\|[^0-9A-Za-z_]` |

**gitleaks, and GitLab secret detection,** which uses gitleaks rules:

```toml
[[rules]]
id = "kigumi-api-token"
description = "kigumi API token"
regex = '''\b(kgm_[0-9A-Za-z]{38})\b'''
keywords = ["kgm_"]
```

### Drop look-alikes

Check the checksum before you alert. It needs no call to kigumi. It is the CRC32 of everything before it, in base62:

```python
import zlib
B62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
def is_kigumi_token(tok):
    body, want = tok[:-6], tok[-6:]
    n, out = zlib.crc32(body.encode()), ""
    for _ in range(6):
        n, r = divmod(n, 62)
        out = B62[r] + out
    return tok.startswith("kgm_") and len(tok) == 42 and out == want
```
