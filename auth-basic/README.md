# auth-basic

Username and password sign-in for [kigumi](https://kigumi.sadman.xyz/kigumi). Good for small teams, homelabs and scripts. If you have an identity provider, use [auth-oidc](../auth-oidc/README.md), alone or next to this one.

- You manage users from the command line. Changes apply without a restart.
- People sign in on a page, and scripts with HTTP Basic.
- Too many failed attempts lock the user name or the address out.

## Quick start

Add the plugin to `kigumi.yml`:

```yaml
plugins:
  - name: auth-basic
    run: ./kigumi-plugins/auth-basic/bin/auth-basic
    trustRoot: true
```

Create a user, where your `kigumi.yml` is:

```sh
kigumi plugins exec auth-basic users add alice --groups admins
```

Alice can now sign in from kigumi's sign-in page. Scripts send the password directly:

```sh
curl -u alice:secret https://kigumi.example.com/api/...
```

## Managing users

```sh
kigumi plugins exec auth-basic users add alice --groups dev,ops
kigumi plugins exec auth-basic users passwd alice
kigumi plugins exec auth-basic users groups alice dev     # replaces groups; "" clears them
kigumi plugins exec auth-basic users remove alice
kigumi plugins exec auth-basic users list
kigumi plugins exec auth-basic users sign-out             # signs everyone out
```

- The command asks for a password twice, without showing it. In scripts, pipe it: `printf 'pw\npw\n' | kigumi plugins exec auth-basic users add alice`.
- Passwords need at least 8 characters. User names are lowercase.
- The commands work while kigumi runs.
- `kigumi plugins exec` finds the users from `kigumi.yml`. Where the plugin runs on its own, run `auth-basic users` with its `KIGUMI_DATA_DIR` or `KIGUMI_DATABASE_URL`.

### When a change takes effect

| Change | Signed-in browsers | API tokens |
|---|---|---|
| Groups | New groups within 15 seconds. | New groups within the hour. |
| Password | Signed out within 15 seconds. | Keep working. |
| User removed | Signed out within 15 seconds. | Stop within the hour. |

New sign-ins and HTTP Basic follow a change at once. The hour for API tokens is kigumi's `auth.credentials.ownerRefresh`.

With `auth.users: catalog` in `kigumi.yml`, groups and profile come from catalog `User` entities instead. Passwords always stay with this plugin.

## Configuration

| Key | Default | Description |
|---|---|---|
| `sessionTTL` | `12h` | How long a sign-in lasts at most. |
| `label` | `Username and password` | Button text on the sign-in page. |
| `icon` | `lock` | Button [icon](../ui-shell/docs/plugin-pages.md#icons). |
| `addressFailures` | `20` | How many failed sign-ins [lock an address out](#failed-sign-ins). `0` turns it off. |

kigumi keeps the sessions, so its own `auth.sessions` limits (idle timeout, maximum age) apply too.

## Security

- **Protect the database.** It holds the password hashes (bcrypt), and the key that ties each session to the password it signed in with. It is `store.db` in the data directory, or [PostgreSQL](../../kigumi/docs/configuration/database.md).
- **To sign everyone out,** run `users sign-out`. Sessions end within 15 seconds.
- **While the database is away,** nobody can sign in with a password. Sessions go on for a short time, then kigumi answers 503 until it is back.

Before something sensitive, such as making an API token, kigumi asks people to confirm it's them. The plugin then shows its form as **Confirm it's you** and asks for the password again.

### Failed sign-ins

The sign-in page and HTTP Basic count failures together, over 15 minutes:

| Failures | Locked | Stops |
|---|---|---|
| 5 for one user name | That name, for a minute. | Guessing one user's password. |
| `addressFailures` from one address, for any users | That address, for 15 minutes. | Trying a few common passwords on many users. |

- A locked sign-in fails just as a wrong password does.
- A successful sign-in clears the user's failures, never the address's.
- An IPv6 address counts by its /64.
- All replicas of the plugin count together, and a restart doesn't end a lockout.

**Behind a proxy,** list the proxy in kigumi's `server.trustedProxies`. Otherwise every caller has the proxy's address, and one attacker locks everyone out.

Many users behind one NAT share an address too. Raise `addressFailures` for them.

## Metrics

kigumi adds these to `/_kigumi/metrics` with `plugin="auth-basic"`, along with [the SDK's metrics](../sdk/README.md#the-sdks-metrics). It counts started sessions itself, in `kigumi_auth_signins_total`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `auth_basic_password_checks_total` | counter | `result` (`success`, `wrong_password`, `unknown_user`, `locked`, `unavailable`) | Passwords checked, on the sign-in page and over HTTP Basic. |
| `auth_basic_lockouts_total` | counter | `by` (`user`, `address`) | Lockouts after too many failed sign-ins. |

What a rise in a `result` means:

- **`unknown_user`:** someone is guessing names.
- **`wrong_password`, across many users:** someone is trying common passwords.
- **`locked`:** refused without checking the password, because the user or address is locked out.
- **`unavailable`:** not checked, because the database is away.

## Development

```sh
make build
make test
```
