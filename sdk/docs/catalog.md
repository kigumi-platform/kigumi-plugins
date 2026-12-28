# The catalog

Read entities, select them, and use their fields in templates and expressions.

## `catalog`

List the entities your plugin acts on, and keep them:

```go
cc := &catalog.Client{Core: os.Getenv("KIGUMI_CORE"), Token: os.Getenv("KIGUMI_TOKEN")}
hooks := &catalog.Cache[[]webhook]{What: "webhooks", TTL: 30 * time.Second,
	Fetch: func(ctx context.Context) ([]webhook, bool, error) {
		var out []webhook
		complete, err := cc.List(ctx, catalog.Query{Kind: "outgoingwebhook.notify.kigumi"}, "", func(b json.RawMessage) { /* decode, append */ })
		return out, complete, err
	}}

list, complete := hooks.Load(ctx)
if !complete {
	// Something missing can be in a source the catalog has not read yet:
	// don't act on its absence. Wait, or answer 503.
}
```

**Watch `complete`.** The catalog can answer before it has read every source, such as while a git repository still clones. Never fall back to a default or deny because an entity is missing from an incomplete answer.

- **`List`** reads every page. It asks as the plugin, or as a person when you pass their `X-Kigumi-Identity` token.
- **A kind the catalog doesn't load** gives an empty, complete list.
- **No catalog installed** is `catalog.ErrNoCatalog`. You get it from `List` and from reading one entity. Don't treat it as "there are none": the catalog can be away only while it is being replaced.
- **`Cache`** keeps the last complete answer. An incomplete one never replaces it, and is asked again after `Retry`. So nothing disappears while the catalog restarts. A slow catalog delays you by at most a second once the cache has an answer.
- **`QueryEntities`** asks with an entity selector, as a person sees the catalog. `QueryAsPlugin` does it as the plugin, for selectors in your own config.

### Hear changes at once

A `Watcher` tells you when entities change, so you don't wait for the cache to expire:

```go
// manifest: "events": {"subscribes": ["catalog.entity.changed.v1"]}
w := catalog.NewWatcher(core, token, catalog.WatcherOptions{})
hooks.Watch(w, "outgoingwebhook.notify.kigumi") // the cache reads again at its next Load
w.On([]string{"Policy"}, func(c catalog.Change) { kick() }) // or wake a loop
go w.Run(ctx)
```

Name a kind with its group, such as `policy.rbac.kigumi`. A bare name such as `Policy` matches that kind in every group.

Two changes tell you to read the whole kind again:

- **`Relist`:** the watcher could have missed something. You get it at the start, after core restarts, and every resync.
- **`Many`:** more than 500 entities changed at once.

What to keep in mind:

- **Keep the cache's TTL,** or your loop's interval. Events are hints, and one can get lost.
- **Handlers must not block.** They run in order, one at a time.
- **To keep the trace,** use `c.Context(ctx)`, or `controller.EnqueueTraced(c.TraceParent, key)`. A loop that wakes once for many changes can use the latest one's.
- **`Invalidate`** makes the cache read again, and keeps what it has until that works.

### Keep in step with the catalog

`Reconcile` runs your loop: at once, at each kick, and at least as often as you ask:

```go
kick := make(chan struct{}, 1)
w.On([]string{"Policy"}, func(catalog.Change) {
	select {
	case kick <- struct{}{}:
	default: // one is waiting already
	}
})
catalog.Reconcile(ctx, kick, time.Minute, func(ctx context.Context) (time.Duration, bool) {
	list, complete := policies.Load(ctx)
	apply(list)
	return 0, complete // 0: nothing is due before the minute is over
})
```

Return `false` when you couldn't finish, such as while the catalog starts. The next try then comes after 5 seconds, and the wait doubles up to your interval. A kick starts the waits over.

### Report status on entities

Show on an entity's page what your plugin did with it, as a Kubernetes controller writes an object's status:

```go
// manifest: "optional": ["entity-status.v1"]
st := catalog.NewStatusReporter(core, token)
go st.Run(ctx)
st.Report("outgoingwebhook.notify.kigumi:default/dev-chat",
	catalog.Condition{Type: "Ready", Status: "False", Reason: "SecretMissing", Message: "Secret dev-hooks cannot be read"})
st.Remove(ref, "Delivering") // drop conditions you no longer observe
st.Clear(ref)                // when the plugin no longer acts on it
```

- **Everyone who can read the entity sees the message.** Leave out secrets, their paths, and URLs the entity doesn't show.
- **`Ready`** (`catalog.ConditionReady`) sums up the others. Every plugin that acts on an entity reports it.
- **`Severity`** says how bad `False` is. `SeverityError` is the default. Error and `SeverityWarning` count as problems on the page. `SeverityInfo` doesn't, such as for a schedule paused on purpose.
- **`Report`** changes only the conditions you give it. The others stay.
- **`Report`, `Remove` and `Clear` never block.** `Run` sends changes, tries again while the catalog is away, and sends everything again every two minutes (`WithStatusResend`), since a catalog without a database keeps status in memory.

**When several replicas of your plugin run,** each sends its whole set of conditions. If all replicas work a condition out from the catalog, they agree. If only one replica sees it, such as how the last delivery went, report it with `catalog/observed`. It keeps the condition in your [store](running.md#store), one for each entity, so every replica reports the same:

```go
var migrations = store.Join(own, observed.Migrations)

go observed.Run(ctx, db, st)
observed.Report(ctx, db, st, ref, condition)
observed.Only(ctx, db, "OutgoingWebhook", refs) // forget the entities that are gone
```

The catalog keeps `lastTransitionTime`. It marks a status stale when the entity changes after it, and drops it with the entity.

### Read one entity

| Call | Reads it as | Use it for |
|---|---|---|
| `ReadAs(ctx, ref, identity)` | The person | What you show them, and whether they can use it at all. |
| `ReadAsPlugin(ctx, ref)` | The plugin | Your own use. |
| `ReadFull(ctx, ref)` | The plugin, in full | Facts nothing can be missing from. |
| `Read(ctx, ref, identity)` | Both | When you need both. |

```go
raw, err := cc.ReadAs(ctx, "component:default/receipts", userToken) // the request's X-Kigumi-Identity
if errors.Is(err, catalog.ErrNotFound) {
	// It isn't there, or they can't read it. Answer the same for both.
}
ok, err := az.Allowed(ctx, userToken, authz.Check{Permission: "x.y.z",
	Resource: &authz.Resource{Type: "catalog-entity", Ref: "component:default/receipts"}})
```

A person's view leaves out refs to entities they can't read, such as a production service's `spec.environment`. So:

- **Never use that view to decide what is allowed.** Give [`authz`](security.md#authz) the ref. The permission plugin reads the entity in full.
- **Never show the full entity** to a person, or put it where they can read it, such as a run's parameters.

`ReadFull` fails with `ErrIncomplete` when the entity refers to something your plugin can't read. Grant the plugin `catalog.entity.read` on those entities.

## `entitymatch`

Let an admin choose entities in your config with an [entity selector](../../../kigumi/docs/catalog-entities/selectors.md):

```go
if err := cfg.Match.Check(); err != nil {
	return fmt.Errorf("invalid match: %w", err)
}
schema["match"] = entitymatch.Schema("Entities that get the tab") // in the configSchema
```

Apply it yourself:

```go
e, err := entitymatch.FromJSON(raw) // a catalog.v1 entity
ok := m.Matches(e)
ok = m.MatchesFor(e, &entitymatch.Identity{Ref: "user:default/alice", Groups: groups, Parents: parents})
```

`me` and `my-groups` need a user, so they select nothing with `Matches`. Take the user from their verified identity, never from a request's parameters.

**Some facts are not in the entity's JSON.** Set them when a selector can ask, or it selects nothing:

| Selector asks for | Set on `Entity` |
|---|---|
| `tiers` | `Tier`, `TierKnown` |
| `problems` | `Problems`, `ErrorProblems`, `ProblemsKnown` |
| `within` | `Ancestors`, `AncestorsKnown` |
| `tier()` or `within()` in a filter | `EnvTier`, `AncestorsOf` |

`Asks` tells you which of these a match needs. `catalog.Client`'s `Hierarchy` has what each entity is inside.

### Filters

`filter` is a CEL expression over `entity` and `user`. `Check` refuses it, so that nothing ignores one by accident. If you apply filters, use `CheckWithFilter`. It checks that the filter compiles and gives a bool.

- **Apply it to the entity as the user sees it.**
- **It fails closed.** An error, too much work (`celx.CostLimit`) or another type than a bool selects nothing.
- **`user`** is null with `Matches`.
- **To narrow down first,** use `WithoutFilters`, and apply the filter later to what is left. `HasFilter` tells you whether there is one.

### In a query string

```go
q := m.Params() // kind, type, owner, label=k=v, relation=type:target...
m, err := entitymatch.FromParams(r.URL.Query())
```

`not` and `filter` have no such form, so a page can't put CEL into a request.

### In an extension's `match`

When you serve tabs or cards to the catalog, leave entities out with `not`, but only if the catalog supports it:

```go
m := cfg.Match.Exclude(entitymatch.Match{Kinds: []string{"Documentation"}})
if !entitymatch.Supports(r, "not") {
	// leave the tab out, or fall back
}
```

Your answer now depends on the catalog's `Kigumi-Match` header. Make its ETag depend on it too.

## `entitytemplate`

```go
// When the config is read: check a template an admin wrote.
t, err := entitytemplate.Parse(cfg.Labels["service"]) // "{namespace}/{name}"
if err != nil {
	return fmt.Errorf("labels.service: %w", err)
}
```

```go
// For an entity: ok is false when it has no value for a field of t.
var e entitytemplate.Entity // as catalog.v1 answers it; embed it in your own type
v, ok := t.Expand(&e, nil)
```

- **For a form's values,** use `Parse(s, entitytemplate.Values)`. Templates can then have `{values.<field>}`, and `Expand` takes the values.
- **For the entities a form's fields hold,** add `entitytemplate.Entities`, and use `ExpandRun`.
- **`Fields`** lists the fields a template names. **`Sole`** says whether it is one field and nothing else. **`ExpandWith`** fills it from a function of yours.

Fields and pipes, such as `{name|slug}`, are in [Expressions](../../guides/expressions.md#templates).

## `celx`

Every plugin that takes CEL uses these options, so a function means the same everywhere:

```go
env, err := cel.NewEnv(append(celx.Options(), cel.Variable("entity", cel.DynType))...)
ast, iss := env.Compile(`within(entity, "domain:commerce") && tier(entity) == "production"`)
if iss.Err() != nil {
	return iss.Err()
}
prog, err := env.Program(ast, cel.CostLimit(celx.CostLimit))
```

`tier` and `within` need facts from the catalog. Give them for each evaluation:

```go
vars, err := cel.FunctionVars(map[string]any{"entity": e}, map[string]cel.LateBoundFunction{
	celx.TierFn:   celx.TierBinding(envTier),
	celx.WithinFn: celx.WithinBinding(ancestors),
})
out, _, err := prog.Eval(vars)
```

- **`envTier`** gives the tier of the Environment a full ref names, or an error.
- **`ancestors`** gives what an entity is inside, or an error. `Hierarchy.Of` in `catalog` is one.

CEL calls them only when an expression uses the function. So fetch the Environments only then.

[Expressions](../../guides/expressions.md#functions) lists all the functions.

## `glob`

```go
glob.Match("*-prod", "payments-prod")    // true
glob.Match("*-prod", "payments-prod-eu") // false: the pattern is the whole value
```

Use it for any selector that takes patterns, so that a pattern means the same everywhere. `*` is any run of characters.

Say in your docs whether a missing field matches. In kigumi's selectors it matches nothing, not even `*`.
