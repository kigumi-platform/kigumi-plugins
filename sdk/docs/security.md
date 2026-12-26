# People and secrets

These packages tell you who is asking, whether they may do something, and which secrets to use.

A typical request goes like this: `identity` checks who it is from, `authz` asks whether they can do it, and `audit` records that they did.

## `identity`

```go
v := identity.NewVerifier(os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_PLUGIN_NAME"), nil)
id, err := v.Verify(r.Context(), r.Header.Get(identity.Header))
switch {
case errors.Is(err, identity.ErrUnavailable):
	// 503: core's keys could not be fetched; the token can be fine
case err != nil:
	// 401
}
// id.Sub, id.Groups, id.Guest, id.Name, id.Email, id.IdP, id.RecentSignIn
```

Make one verifier when the plugin starts, and keep it. It fetches core's keys once and shares them between requests. When a token names an unknown key it fetches again, at most every 30 seconds.

When you call another plugin for the person, send the token on unchanged. What is in it: [Who is asking](../../../kigumi/docs/plugins/requests.md#who-is-asking).

## `authz`

```go
az := &authz.Client{Core: os.Getenv("KIGUMI_CORE"), Token: os.Getenv("KIGUMI_TOKEN")}
ok, err := az.Allowed(ctx, r.Header.Get("X-Kigumi-Identity"), authz.Check{
	Permission: permissions.WorkflowRunRead,
	Resource:   &authz.Resource{Type: "catalog-entity", Ref: "component:default/receipts"},
})
if err != nil || !ok {
	// deny: err means nobody could answer
}
```

In the manifest, list `permission.v1` under `optional`, and your own permissions under `permissions`. [Permissions](../../../kigumi/docs/plugins/permissions.md) explains both.

- **Permissions are off** when no plugin provides `permission.v1`. Every check is then allowed.
- **Set `Required: true`** on the client when your manifest lists `permission.v1` under `requires`. A check then fails while nothing provides it, instead of being allowed.
- **`AllowedBatch`** asks many checks at once, with one answer for each.
- **`Authorize`** does too, and also tells you whether permissions are on.
- **`Decide`** also gives the rule that decided.

A catalog entity goes by its ref alone. The permission plugin reads it itself, in full. In a check's `Context`, write it as `authz.Entity(ref)`. Fill `Attributes` only for a resource that is not in the catalog.

## `permissions`

The names of the permissions that contracts declare, such as `permissions.CatalogEntityRead` and `permissions.WorkflowRunStart`:

```go
ok, err := az.Allowed(ctx, userToken, authz.Check{Permission: permissions.WorkflowRunStart, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
```

Check them, but don't declare them in your manifest: core refuses a manifest that does.

Your own permissions are not here. Name them from your configured name, such as `s.name + ".tokens.manage"`, and declare them.

## `serviceaccount`

When no user is asking, your plugin can act as the service account that kigumi.yml binds to it (`plugins[].serviceAccount`):

```go
sa := serviceaccount.New(os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_TOKEN"), nil)
tok, sub, err := sa.Identity(ctx) // sub: serviceaccount:default/<the bound account>
switch {
case errors.Is(err, serviceaccount.ErrNotBound): // kigumi.yml binds no account to this plugin
case errors.Is(err, serviceaccount.ErrNoAccount): // its ServiceAccount entity, or owner, is gone
case err != nil: // core can't answer now: try again
}
req.Header.Set(identity.Header, tok) // a capability call as the account
```

Your plugin doesn't need to know the account's name. The identity lasts five minutes. The SDK renews it a minute before it ends, once for all callers.

**The account can often read more than a user.** When you use it while a user is asking, check the user's own permission first. Ask only about what they asked about, and never show them what they can't read.

To act as an account that an entity names, such as a Workflow's trigger, use `NewAssumer`. kigumi.yml must allow it (`plugins[].assumeServiceAccounts`), and the account must name your plugin in `spec.assumableBy`. Check yourself that the account fits the work, such as that it has the same owner.

## `audit`

Record what your plugin did in core's audit trail. You can record your own types, declared in the manifest's `audit.types`, and those of the capabilities you provide. [Audit events](../../../kigumi/docs/plugins/audit.md) explains how to choose and declare them.

```go
rec := audit.New(os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_TOKEN"))
go rec.Run(ctx) // sends what Report queued
```

**An action that must not happen unrecorded:** record it first, and refuse the action when that fails.

```go
ev := audit.Event{Type: "auth-token.token.create", Outcome: audit.Success,
	Resource: &audit.Resource{Type: "token", ID: id}, Data: map[string]any{"scopes": scopes}}
if err := rec.Record(r.Context(), r, ev); err != nil {
	http.Error(w, "the audit trail is unavailable", http.StatusServiceUnavailable)
	return
}
```

**An action already done,** such as a denial: queue it.

```go
rec.Report(r.Context(), r, audit.Event{Type: "auth-token.token.create", Outcome: audit.Denied, Reason: "scope_not_held"})
```

Pass the request you acted on, and core records the person it came from. Pass `nil` for work of your own: the plugin is then the actor.

| | `Record` | `Report` |
|---|---|---|
| Returns | Once the events are on disk, all or none. | At once. |
| Trail or core away | Fails with `ErrUnavailable`. | `Run` tries again, in order. |
| Core refuses the event | Fails with an `*Error`: a bug in your plugin. | Drops it and logs an error. |

- `Record` sends in batches of 100.
- `Report` holds 10,000 events (`WithMaxQueue`). Past that it drops the oldest and logs how many.
- Core takes a request's identity until 10 minutes after it expired. It refuses events queued longer.
- `Data` holds only what the type's schema allows. Never a secret, only its id.

## `credential`

A credential in your config, such as a token to read a git host. The admin writes where it comes from, and that source's settings:

```yaml
read:
  source: token
  token: { file: api }
```

In Go, one `Use` gives you both the check and the config schema:

```go
type hostConfig struct {
	ID   string            `json:"id"`
	Read credential.Config `json:"read"`
}

var readUse = credential.Use{Sources: []string{credential.Token}}
```

```go
if err := c.Read.Check("hosts."+c.ID+".read", readUse); err != nil {
	return err
}
if c.Read.Set() {
	token = readFile(secretsDir, c.Read.TokenFile())
}
```

```go
"read": credential.Schema("The host API's read-only credential", readUse, map[string]string{
	credential.None:  "public repositories are read anonymously",
	credential.Token: "a read-only token",
}),
```

| Source | The credential |
|---|---|
| `none` | None. The default, always possible. |
| `token` | A token or password in a file of the plugin's `secretsDir`. |
| `aws` | AWS credentials from the SDK's default chain, with an optional role. |

`Check` refuses a source you don't take, settings of another source, and a token file that is a path. A new way to sign in becomes a new source, so existing config keeps working.

## `teamsecret`

An entity names a secret and never holds it, such as an OutgoingWebhook's `signingSecret: dev-hooks`. Read it from the folder of the entity's **owner**:

```go
// secretsDir/default/dev/dev-hooks, for an entity owned by group:default/dev
v, err := teamsecret.Read(c.SecretsDir, ownerRef, "dev-hooks")
ok, err := teamsecret.Exists(c.SecretsDir, ownerRef, "dev-hooks") // for validators: only whether it is there
```

A team can then name only its own secrets. Otherwise it could send another team's token to its own address.

- **The platform fills the folders,** `<namespace>/<group>`, such as from a Kubernetes Secret for each team or with Vault agent.
- **Errors** name the secret and its folder, never the content.
- **A shared entity** still uses its owner's folder.
- **Your own config's secrets** ([`credential`](#credential)) are the platform's. They stay in `secretsDir` itself.

## `oidc`

Checks a token signed by an OpenID provider. `auth-oidc` uses it for sign-ins, and `auth-token` for the tokens of CI jobs.

```go
keys := &oidc.KeySet{Client: httpClient}
j, err := oidc.ParseJWS(raw) // header, payload and signature
if err == nil {
	err = keys.Verify(ctx, jwksURI, j)
}
```

**This checks only the signature.** Check the issuer, audience and times yourself. They differ between a sign-in and an exchanged token.

- **Algorithms:** RS, PS and ES. Never HS or `none`.
- **Keys** are kept for an hour (`KeysTTL`). A token with an unknown key fetches them again, at most every 10 seconds (`MinRefetch`), so made-up tokens can't flood the provider. When a fetch fails, the old keys stay.
- **`CheckEndpoint`** refuses a provider's URL unless it is https, or http to this host.
- **`oidctest`** makes keys and signed tokens for your tests.

## `secretstore`

Provides `secret-store.v1` for a plugin that connects a secret backend. You write a `Backend`, which asks the backend. The package does the rest: it reads the `SecretStore`, holds it to the administrator's limits, checks paths and answers the contract.

```go
p := secretstore.NewProvider(core, token, client)
p.Routes(mux)

// at each config
c := secretstore.Connection{
	Name: "vault", Type: "vault", Title: "Vault",
	Parameters: []secretstore.Parameter{{Name: "mount", Pattern: mountRE, Required: true}},
	Allow:      rules, // []secretstore.Rule
	Backend:    backend,
}
if err := c.Check(); err != nil {
	return err
}
p.Set([]secretstore.Connection{c})
```

| `Backend` | What you answer |
|---|---|
| `Ready` | Whether your sign-in works for the store, and can't read values. Nothing else is asked until it does. |
| `Lookup` | How each secret is: found, missing, deleted. |
| `List` | The folders and secrets directly in a folder. |
| `Location` | Where a tool finds a secret. Don't ask the backend. |
| `Place`, `FolderURL` | Where the store is, for people. |

- **Return `NotReady(reason, message)`** for what someone must fix. People read the message, so never put the backend's own answer in it.
- **Return any other error** when the backend is down. It is answered as unavailable, never as a missing secret.
- **`Rule`** has the owners, paths and parameters a store can have. A store must fit all of one rule.
