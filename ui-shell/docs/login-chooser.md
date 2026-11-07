# Login chooser

The sign-in page shown when kigumi has more than one way to sign in.

`GET <mount>/login` (`/home/login` by default) is the sign-in page when kigumi has more than one way in (SSO, password, guest, ...). Core sends unauthenticated users to it, as `login?next=<path>`, when `ui.v1` is installed and at least two auth providers have a login page; with one, core sends them straight to that provider's page. Core lets everyone reach it without signing in.

It is a `bare` shell page, so the title, logo and colours of the branding apply. Its script reads `/_kigumi/me` and:

- takes `next` from the query when it is a same-site path (a leading `/` not followed by `/`, `\` or a space or control character, and no control characters anywhere), else `/`;
- sends a signed-in user (not a guest) straight to `next`; a guest sees the choices, so they can sign in for real;
- lists one link per entry of `logins` (`{name, label, href}`), labelled with `label`, to `href?next=<next>`; entries whose `href` is not a same-site path are dropped. The first link has focus;
- with exactly one entry, goes straight to it; with none, says that no sign-in methods are configured; if `/_kigumi/me` fails, says so with a Try again link.

The response has `Cache-Control: no-store`, `X-Frame-Options: DENY` and a CSP like auth-basic's login page (`default-src 'none'`, `connect-src 'self'` for `/_kigumi/me`, `frame-ancestors 'none'`). Its one inline script is static, kept in `web/login.js`, and allowed by its SHA-256 hash in `script-src`, so nothing else inline can run. Without JavaScript the page says it needs it. Other methods on the path get the plugin's JSON `404`.
