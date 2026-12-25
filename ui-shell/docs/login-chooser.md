# Sign-in chooser

When kigumi has two or more ways to sign in, people first choose one, such as company sign-in, a password or guest access. With only one, core sends them straight to it.

The page is at `<mount>/login`, which is `/home/login` by default. You set nothing up. It uses your [branding](branding.md), and works without JavaScript.

## What it shows

- **One link for each way in,** with the label its plugin gives. The first one stands out. Guest access comes last, after "or".
- **After sign-in,** people go to the page they wanted (`?next=`). Only paths on the same site are accepted. For anything else, they go to `/`.
- **People who are signed in** go straight on. Guests see the choices, so that they can sign in for real.

| When | People get |
|---|---|
| There is one way in | A redirect to it. |
| There is none | A message that no sign-in methods are configured. |
| Core doesn't answer | `503`, with a "Try again" link. |

## For security reviews

- **It asks core as nobody.** It reads `/_kigumi/me` without cookies or tokens, because the ways in are the same for everyone.
- **`next` must be a path.** It starts with one `/`, not followed by `/`, `\`, a space or a control character, and has no control characters at all. A way in whose own link isn't such a path is left out, and so is one without a label.
- **It can't be framed or stored.** It has `X-Frame-Options: DENY`, `frame-ancestors 'none'` and `Cache-Control: no-store`.
- **Only its own script runs.** The policy starts with `default-src 'none'`, and allows the one script by its SHA-256 hash. `connect-src 'self'` is for `/_kigumi/me`.
- **Anyone can open it** without signing in. Methods other than `GET` get `404`.
