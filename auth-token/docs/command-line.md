# Signing in from the command line

`kigumi auth login` gets an API token without anyone copying it from a page:

```sh
kigumi auth login     # opens your browser
kigumi auth logout    # ends the token
```

You authorize the tool in your browser, where you are already signed in. The tool then gets an ordinary API token of yours. It is listed on **API tokens**, with the usual expiry and idle rules, and you can revoke it there.

Your sign-in plugin's MFA and policies apply, because authorizing happens on a page. Any tool can sign in this way through the [`cli-login.v1`](../../../kigumi/spec/capabilities/cli-login.v1/openapi.yml) contract.

## Two ways to sign in

| Way | Use it for | What happens |
|---|---|---|
| This browser (loopback, RFC 8252) | A machine with a browser. | The tool opens `/tokens/cli` in your browser. Once you authorize, the browser goes back to the tool with a one-time code. |
| Device code (RFC 8628) | A machine without one, such as over SSH. | The tool shows a code like `WDJB-MJHT`. Open `/tokens/device` on any device and enter it. |

In the first way, the browser only goes back to an `http` address on `127.0.0.1`, `[::1]` or `localhost` with a port. In the second, the tool asks every 5 seconds until you answer.

## Before you authorize

**Authorize only if you just ran the command yourself.** Anyone with the token can act as you. **Deny** tells the tool no, and nothing is made.

The page shows who is asking:

- the tool and the machine, such as **kigumi CLI on laptop-7**
- which way it signs in, and when it started
- the client as the tool names itself, such as `kigumi/1.4.0 (linux/amd64)`
- the address the request came from, and whether it is the same as yours
- what the token can do, and how long it lasts
- the sign-in it replaces, if there is one

The address is a hint, not a check. A device sign-in over SSH comes from another machine, so its address differs.

### Give it less

You can narrow what the tool asked for, never widen it:

- untick a plugin or a permission
- turn a plugin's read and change into read only
- shorten the lifetime

A request for full access shows a red warning. You can narrow it to read only, or to plugins you pick. The tool is told what it got.

The server checks this too. An empty scope list or permission list means no limit, so it is refused when the tool asked for a list.

### What you need

- the permission `auth-token.cli-tokens.create`
- a [recent sign-in](access.md#making-one-needs-a-recent-sign-in); the page sends you to sign in again, and back
- to hold the permissions the tool gets, checked as you authorize

A token can't authorize a login. So a leaked one can't make more.

## One token per machine

Signing the same tool in again on the same machine ends the token it had before. The machine is told apart by its host name. Tokens of other tools there keep working. The list shows that one as **Replaced by a new sign-in**. So running `kigumi auth login` again doesn't pile up tokens, and the new one doesn't count twice against `maxPerUser`.

`kigumi auth logout` ends the token the tool holds. The list shows it as **Signed out**.

## Phishing

With the device flow, anyone can start a login and send you its code, or a link with the code filled in. If you authorize it, the token goes to their machine.

The page's address and warning help, and you are notified of each sign-in (`notify.cliSignIn`). But someone in a hurry can still authorize. The browser flow doesn't carry this risk in the same way: its token goes only to a tool on your own machine.

If your people never sign in from machines without a browser, turn the device flow off:

```yaml
config:
  cliLogin:
    device: false
```

A tool that tries it then gets `400`, and `/tokens/device` tells people it is turned off.

## Limits

| Limit | Value |
|---|---|
| Time to authorize | 10 minutes |
| Logins waiting | 1000, and 10 from one address (`429 rate_limited` beyond) |
| Wrong codes one person can enter | 10 in 10 minutes |
| Token lifetime | `cliLogin.maxLifetimeDays`; asking for more is `400` |
| Lifetime when the tool asks for none | The shorter of `defaultLifetimeDays` and `cliLogin.maxLifetimeDays` |

An IPv6 address counts by its /64. The limits count over all replicas of the plugin.

Logins waiting are kept in the plugin's database, so they survive a restart, and any replica can finish them. The id, the user code and the one-time code are kept only as hashes.

## How it is protected

The tool proves the login is its own with PKCE (RFC 7636, S256). It sends a hash of a secret when it starts, and the secret itself when it takes the token. Seeing the login's id, the code or the redirect is not enough. A wrong secret or code ends the login, and a token is handed out only once.

Each answer is an [audit event](../README.md#audit-events). The log line `API token created` has `via=cli-login`, the way it signed in (`flow`) and the address it came from (`from`).
