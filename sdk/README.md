# SDKs

Libraries for writing kigumi plugins, one directory per language. They are
optional: the plugin protocol is plain HTTP, and every SDK only wraps it.

| Directory | Module | Packages |
|---|---|---|
| [`go/`](go) | `kigumi.sadman.xyz/kigumi-plugins/sdk/go` | `authz`: ask `permission.v1` whether the user may do something, batched and fail-closed; no provider means permissions are off. `permissions`: the permissions the contracts declare, such as `workflow.run.start`, as constants tied to the contracts. `logs`: log the way core reads it. `tracing`: send the plugin's own spans, of the requests it serves, the calls it makes and its reconciles, to the collector core sends its spans to, in core's traces. `teamsecret`: read the secrets catalog entities name from their owner group's folder of the plugin's secrets directory, so a team names only its own. `credential`: a credential in a plugin's config, a `source` (`none`, `token`, `aws`) and that source's block, with its checks and config schema. `editurl`: edit link patterns for sources. `entitymatch`: the entity selector of `kigumi/spec/catalog` (selector.yml), as a type: match, check and read it from a query string. `entitytemplate`: field templates such as `{namespace}/{name}` or `{name|slug}`, filled in from an entity. `catalog`: list catalog.v1 entities and cache them, knowing whether the catalog had read every source, hear their changes at once (`Watcher`), and read one for a permission check about a person. `identity`: check the X-Kigumi-Identity token of a request made for a person. `serviceaccount`: the identity of the service account kigumi.yml binds to the plugin, to call capabilities as it when no user is asking. `celx`: the CEL functions kigumi's expressions share, `ref` and `tier`. `glob`: the patterns kigumi's selectors take, `*` for any run of characters. `oidc`: check OpenID Connect and JWT signatures: JWKS keys cached and refetched when an unknown key signs, RS/PS/ES only, and the endpoint rules (https, plain http only to this host); `oidctest` signs tokens for tests. `picker`: write a `picker.v1` provider: the types of its answers, its limits, the reading of its requests and its error answers, tied to the contract. `workflowfields`: a Workflow's entity fields, read and resolved as workflow.v1 says, for workflow engines. `workflowruns`: what workflow engines share when they show and act on runs: workflow.v1's statuses and actions, the permission each action needs, the context of a permission check on a run, log pages, the runs' metrics, and workflow.v1's own event type, `RunChanged`, with its data. `notifychannel`: the deliveries' metrics every notify-channel.v1 channel serves alike. `auditsink`: write an `audit-sink.v1` plugin, keeping a copy of core's audit log somewhere: the server, its config, health and batch checks, with only the place to write. `events`: publish events through core's event hub without blocking the change, queued, batched and retried in order, and watch them with an `Informer` that lists then watches, relisting when its version is gone and resyncing. `eventlog`: keep the events a plugin made on disk until core has taken them, tell one sent again, and answer them to `listEvents`. `spool`: keep webhooks taken on disk until they are worked on, a slow sender holding up no other. `audit`: record what the plugin did in core's audit trail, as the person whose request it acted on: synchronously for actions that must not happen unrecorded, or queued and retried. `controller`: reconcile by key, idempotently, from a rate-limited work queue that never hands one key to two workers and backs off a failing key. `route`: name the route pattern answering each request, for core's request metrics. `listener`: serve on the address core or the deployment gives, never one fixed in code, and answer a container's health check with `-probe`. `envfile`: take the token from a mounted secret file, `KIGUMI_TOKEN_FILE`, instead of the environment. `health`: answer `/_kigumi/health` with Kubernetes-style conditions, ready when the ones that gate traffic are True. `metrics`: serve Prometheus metrics named after the plugin at `/_kigumi/metrics`, which core adds to its own, and tie them to the README. `pager`: the kit's pager on a page made on the server, with page links, the same as `pager.js` draws it. `timezone`: write times for people in kigumi.yml's zone or a reader's, with the zone written, and fill in notify.v1 `timestamps`. |

The plugins in this repository use the Go SDK through a `replace` directive in
their `go.mod`:

```
require kigumi.sadman.xyz/kigumi-plugins/sdk/go v0.0.0
replace kigumi.sadman.xyz/kigumi-plugins/sdk/go => ../sdk/go
```

## `authz`

```go
az := &authz.Client{Core: os.Getenv("KIGUMI_CORE"), Token: os.Getenv("KIGUMI_TOKEN")}
ok, err := az.Allowed(ctx, r.Header.Get("X-Kigumi-Identity"), authz.Check{
	Permission: "workflow.run.read",
	Resource:   &authz.Resource{Type: "catalog-entity", Ref: ref, Attributes: entity},
})
if err != nil || !ok {
	// deny: err means the provider could not answer
}
```

`Authorize` asks many checks in one go and reports whether permissions are
enforced at all; `AllowedBatch` does the same and gives one answer for each,
true where permissions are off. Declare `permission.v1` in the manifest's `optional` list and
the permissions you check in its `permissions` list.

## `permissions`

The permissions the capabilities' contracts declare (`x-kigumi-permissions`), which every provider checks in the same sense, as constants: `permissions.CatalogEntityRead`, `permissions.WorkflowRunStart`, `permissions.DeploymentSourceHistoryRead` and the rest. Check them through `authz` without declaring them in the manifest; core refuses a manifest that does. A test fails when they differ from the contracts. A plugin's own permissions are named for it from its configured name (`s.name + ".tokens.manage"`) and declared in its manifest, with `implies` for those holding one grants too.

```go
ok, err := az.Allowed(ctx, identity, authz.Check{Permission: permissions.WorkflowRunStart, Resource: &authz.Resource{Type: "catalog-entity", Ref: ref}})
```

## `identity`

```go
v := identity.NewVerifier(os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_PLUGIN_NAME"), nil)
id, err := v.Verify(r.Context(), r.Header.Get(identity.Header))
switch {
case errors.Is(err, identity.ErrUnavailable):
	// 503: core's keys could not be fetched; the token may be fine
case err != nil:
	// 401
}
// id.Sub, id.Groups, id.Guest, id.Name, id.Email, id.IdP, id.RecentSignIn
```

Core signs the token for the plugin it calls (EdDSA, audience the plugin's
name, at most five minutes), with keys it publishes at `/_kigumi/jwks`. The
verifier fetches them once, again when a token names a key it does not know
(at most every 30 seconds), and shares one fetch among concurrent requests.
Forward the token unchanged when you call a capability for the person.

## `serviceaccount`

```go
sa := serviceaccount.New(os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_TOKEN"), nil)
tok, sub, err := sa.Identity(ctx) // sub: serviceaccount:default/<the bound account>
switch {
case errors.Is(err, serviceaccount.ErrNotBound):  // kigumi.yml binds no account to this plugin
case errors.Is(err, serviceaccount.ErrNoAccount): // its ServiceAccount entity, or owner, is gone
case err != nil:                                   // core cannot answer now: try again
}
req.Header.Set(identity.Header, tok) // a capability call as the account
```

For a plugin kigumi.yml binds a service account to (`plugins[].serviceAccount`):
the account's identity, which core signs for this plugin for five minutes,
asked for again a minute before it ends, once for all callers. The plugin
need not know the account's name. Check the user's own permission first,
and ask only about what the user asked about: the account may read more
than the user, and what it reads must not reach one who may not.

## `logs`

```go
logs.Setup(os.Stderr, os.Getenv)                       // JSON lines at KIGUMI_LOG_LEVEL, as the default logger
logs.Propagate(os.Getenv("KIGUMI_CORE"))               // names core, for Transport
client := &http.Client{Timeout: 5 * time.Second, Transport: logs.Transport(nil)} // calls to core carry the request's id and trace
hs := &http.Server{Handler: logs.Middleware(handler)} // each request's X-Request-Id and traceparent in its context

slog.InfoContext(r.Context(), "entity saved", "ref", ref) // logged with request_id, trace_id and span_id
req, _ := http.NewRequestWithContext(r.Context(), "GET", core+"/_kigumi/cap/catalog.v1/...", nil) // joins the request's trace
```

Core reads each line as a record, at its level, and logs it with the plugin's
name. Log with the request's context so a request can be followed from
core's log line into the plugin's, and make calls to core with it: core
then continues the request's trace through them, and its spans and log
lines share the `trace_id`. Give `logs.Transport` to every client that may call
core; it adds nothing to calls anywhere but core, such as to an engine or a
webhook, so one client may call both. `http.DefaultTransport` is left as it
is, since code clones it as an `*http.Transport`. The SDK's own clients
(`catalog`, `authz`, `events`, `identity`) use it already. Work that
starts elsewhere, such as an event, takes the trace with
`logs.WithTraceParent`.

## `tracing`

```go
logs.Setup(stderr, getenv)
logs.Propagate(getenv("KIGUMI_CORE"))
shutdown, err := tracing.Setup(context.Background(), tracing.Options{Version: pluginVersion, Metrics: s.metrics}) // Metrics: nil without a registry
if err != nil {
	slog.Warn("cannot send spans; going on without", "err", err) // tracing never stops a plugin
}
defer func() { // sends the spans still held
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutdown(ctx)
}()
```

While core's `telemetry.tracing` is on, core gives each managed plugin the
`OTEL_*` settings of its own collector (`plugins[].telemetry.tracing` changes them,
`plugins[].env` overrides them; an external plugin is given them where it
runs). `Setup` reads them and makes `logs` record spans in the trace core
started or continued: a server span for each request `logs.Middleware`
serves, named for its route (see `route`), a client span for each call
through `logs.Transport`, whose span becomes the parent of core's, and an
internal span for each `controller` reconcile. Give `logs.Transport` to the
plugin's other clients too, such as to an engine or a webhook, for their
spans: it sends the traceparent only to core. Without an endpoint, or with
`OTEL_SDK_DISABLED=true` or `OTEL_TRACES_EXPORTER=none`, `Setup` does
nothing and the traceparent core sent passes on as before.

It counts the spans it sends and drops in `tracing_spans_exported_total` and
`tracing_spans_failed_total`, among [the SDK's metrics](#the-sdks-metrics),
served also while tracing is off (at 0), so an alert on failures holds
either way.

## `events`

Publish the event types your manifest declares (`events.publishes`) through core's event hub. An event is a hint that something you own changed, never the state: watchers ask you for the current state, so a lost event only delays them until they list again. `Publish` therefore never blocks or fails the change: it queues (dropping the oldest past 10,000 events, `WithMaxQueue`), and `Run` sends the queue in order, in batches of up to 500, waiting and trying again while core is away, busy (`429`, honouring `Retry-After`) or not yet ready for the plugin, and dropping with an error log what core refuses as wrong (an undeclared type, data off its schema). Publish after the state is saved.

```go
pub := events.NewPublisher(os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_TOKEN"))
go pub.Run(ctx) // sends what is queued for a moment more once ctx ends

// after saving:
pub.Publish(events.Event{Type: "notifications.inbox.changed.v1", Subject: user, To: []string{user}})
pub.PublishContext(r.Context(), evs...) // for a request: each event carries its trace
```

Watch the types your manifest subscribes to (`events.subscribes`) with an `Informer`, as Kubernetes' informers do: it takes the hub's head, calls `List` to read the owner's state, then watches from the head, moving its version on with each event and bookmark. After a disconnect it watches again from the last version, backing off from 500 ms to 30 s; when that version is gone (`410`, a core restart) it lists again; and it calls `List` every `Resync` (10 minutes ±10%, negative for never) while the watch stays open, so a missed event heals by itself. `401` and `403` (the plugin not registered yet, a manifest without the subscription) are tried again, a `403` logged as an error once. `OnEvent` gets each `events.Received` (a CloudEvent with its `ResourceVersion`) and must return quickly: enqueue a key. `HasSynced` is true once `List` has succeeded, `Live` while a stream is open. Give `HTTP` a client without a `Timeout`: a stream lasts minutes.

To carry on after a restart without listing, keep the version reached: `OnVersion` gets it once every event before it has returned from `OnEvent`, and on bookmarks; pass it back as `ResourceVersion`, and `List` is called only when it is gone. A plugin that kigumi.yml lets export events (`plugins[].exportEvents`) sets `Exportable` to hear every type that may leave kigumi, with its data, instead of its subscriptions.

An event is a hint and the owner's state the truth, so pair the informer with a `controller` that reconciles by key:

```go
ctl := controller.New("greetings", func(ctx context.Context, key string) (controller.Result, error) {
	g, err := owner.Get(ctx, key) // the current state, not what the event said
	if errors.Is(err, errNotFound) {
		return controller.Result{}, forget(ctx, key)
	}
	if err != nil {
		return controller.Result{}, err // retried with backoff
	}
	return controller.Result{}, apply(ctx, key, g)
}, controller.Options{Workers: 4})

inf := events.NewInformer(os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_TOKEN"), events.InformerOptions{
	Types: []string{"hello.greeting.*"},
	List: func(ctx context.Context) error {
		keys, err := owner.Keys(ctx)
		ctl.Enqueue(keys...)
		return err
	},
	OnEvent: func(ev events.Received) { ctl.EnqueueTraced(ev.TraceParent, ev.Subject) }, // the reconcile joins the trace of what caused the event
})
go inf.Run(ctx)
go ctl.Run(ctx)
```

## `eventlog`

For events that must not be lost, such as those made from webhooks a tool was told were taken. `Append` writes them to disk before it answers, leaving out any with a `Key` kept already; `Publish` sends them to core in order and remembers how far it got; `List` is the contract's `listEvents`.

```go
log, err := eventlog.Open(filepath.Join(dataDir, "events.jsonl"), 24*time.Hour, time.Now)
go log.Publish(ctx, events.NewPublisher(core, token), eventlog.PublishOptions{})

taken, err := log.Append([]eventlog.Event{{ID: id, Type: "scm.push.v1", Subject: repo, Time: now, Data: data, Key: key}},
	eventlog.Limits{Bytes: 256 << 20, DropOldest: true})
page, next, err := log.List(cursor, 100, nil) // eventlog.ErrGone is a 410
```

Core takes at most 16 KiB of data with an event (`MaxData`): give `PublishOptions.Shorten` when yours can have more.

## `spool`

Webhooks taken and not yet worked on, a file each, written before the sender is answered. Each lane (a git host, a registry) is worked on apart, oldest first.

```go
sp, err := spool.Open(filepath.Join(dataDir, "spool"), 10000)
go sp.Work(ctx, repositoryOf, makeEvent, nil)

err = sp.Put(&spool.Item{ID: spool.SafeID(delivery), Lane: host.ID, Received: now, Body: body}) // spool.ErrFull is a 503
```

`makeEvent` answers nil to let go of an item, a `*spool.Later` when only it and its repository's have to wait, and any other error when the lane has to. An item can be worked on again after a stop, so what it makes needs a `Key`.

## `audit`

Record what your plugin did in core's audit trail (`POST /_kigumi/audit`): the audit types of the capabilities you provide, and your own, declared in your manifest's `audit.types`. Pass the request you acted on, so core records the person it came from: it checks the identity it signed for you, so you cannot name anyone else. Pass `nil` for work of your own; the actor is then the plugin.

```go
rec := audit.New(os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_TOKEN"))
go rec.Run(ctx) // sends what Report queued, for a moment more once ctx ends

// An action that must not happen unrecorded: record first, refuse on failure.
ev := audit.Event{Type: "auth-token.token.create", Outcome: audit.Success,
	Resource: &audit.Resource{Type: "token", ID: id}, Data: map[string]any{"scopes": scopes}}
if err := rec.Record(r.Context(), r, ev); err != nil {
	http.Error(w, "the audit trail is unavailable", http.StatusServiceUnavailable) // errors.Is(err, audit.ErrUnavailable)
	return
}

// An action already done, such as a denial: queue it.
rec.Report(r.Context(), r, audit.Event{Type: "auth-token.token.create", Outcome: audit.Denied, Reason: "scope_not_held"})
```

- `Record` returns once the events are on disk, all or none, in batches of 100. It fails with `ErrUnavailable` when the trail cannot take them or core is away, and with an `*Error` when core refuses them as wrong, such as a type you may not record.
- `Report` never blocks. `Run` sends the queue in order, waits and tries again while core is away, busy (`429`, honouring `Retry-After`) or the trail unavailable, and drops with an error log what core refuses as wrong. Past 10,000 queued events (`WithMaxQueue`) it drops the oldest and logs how many.
- Core takes a request's identity for 10 minutes after it expired; events queued longer are refused.
- Data holds only what the type's schema allows: never a secret, only ids of them.

## `controller`

A controller reconciles by key, as Kubernetes' controllers do: the `Reconciler` reads the desired and the actual state for a key now and makes them meet, so it must be idempotent and must not rely on the event that queued the key, which may be late, repeated or missing (the informer's resync queues every key again). An error or a panic (recovered, logged with the key) retries the key after a backoff from 100 ms doubling to 5 minutes, ±10% (`BaseBackoff`, `MaxBackoff`); a success forgets its backoff, and `Result.RequeueAfter` reconciles it again later. `Run` runs `Workers` workers until its context ends, then waits for the reconciles in flight. `Stats` counts reconciles, errors and panics, with the last error, for health conditions and metrics.

`Queue` is the work queue beneath, with client-go's semantics: a key added while it waits waits once, a key added while a worker has it (between `Get` and `Done`) is queued again after `Done`, so two workers never hold one key; `AddRateLimited` adds it after its backoff, `Forget` resets that, `AddAfter` adds it later and `ShutDown` makes `Get` answer shutdown.

## `health`

Core polls `/_kigumi/health` every 2 seconds: `200` is ready for traffic, any other answer alive but not ready, and no answer at all for three polls a hung plugin it restarts. `health.Conditions` answers it with the plugin's conditions, which admins see on core's status page and in `kigumi plugins status`:

```go
// in newServer: only these gate traffic; others are for admins.
s.health.ReadyWhen(health.Configured, "SourcesListed")

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.cfg.Load() != nil)
	s.health.Write(w) // 200 or 503, {"status", "conditions"}
}

// wherever the state changes, such as after a sync:
s.health.Set("SourcesListed", false, "WaitingForSources", "Waiting for catalog sources")
```

Which conditions to report:

- **`Configured`**, always, with `SetConfigured`: True once the plugin took a config from core, else False, `WaitingForConfig`. A plugin that only serves pages, such as `api-docs` or `diagram-d2`, reports it alone. A test fails any first-party plugin whose `handleHealth` does not answer through `health` with `Configured` (`sdk/go/health_test.go`).
- **One condition for each thing outside the plugin it fetches, loads or calls**, named for what is well: `RepositorySynced` for a clone, `FeedsFetched`, `PoliciesLoaded`, `ProviderDiscovered`, `DaguReachable`, `MailServerReachable`. `SetResult(type, err, okReason, failReason)` sets one from how its latest try went; before a first try, set it `Unknown` with a reason such as `NothingSentYet`, so the status page does not claim what nobody has seen.
- **Not another plugin's health**: a catalog source or a calendar source that is down says so on its own conditions, and core shows them; a consumer reports what it does with their answers, such as the catalog's `Complete`.
- **Gate traffic only on what the plugin cannot serve without**: `ReadyWhen(health.Configured, "PoliciesLoaded")` for a permission provider that decides nothing without policies. A source that serves what it has, problems included, once its first fetch ended takes `ReadyWhenTried("RepositorySynced")`, so consumers do not read it as empty while it loads. A service that is away while the plugin still serves, such as a mail server whose emails core tries again, is for admins only: a False condition there still fires `KigumiPluginConditionFalse` after 15 minutes.

`Set` keeps a condition's `lastTransitionTime` until its status changes, and panics on a type or reason that is not CamelCase, or a 17th condition, since core would drop it. Without `ReadyWhen`, any False condition makes the answer 503. A 503's `status` is the message of the first False condition, else of the first Unknown one with a message, such as a first clone going on. The zero value is ready to use and safe for concurrent use. Answer quickly and without the locks your work holds: an answer that never comes is a hang.

## `listener`

A plugin never picks its own address: one fixed in its code is one another plugin may have fixed too. Core gives a managed plugin a unix socket of its own, in a folder only core and its plugins read, as `KIGUMI_LISTEN=unix:<path>`; whoever runs a plugin on its own gives it `-listen`, such as `127.0.0.1:8081`, or `127.0.0.1:0` for any free port, or sets `KIGUMI_LISTEN` themselves.

```go
listen := flags.String("listen", "", "address to serve on when run on its own; core gives a managed plugin a socket of its own")
// ...
addr, err := listener.Address(*listen, getenv) // KIGUMI_LISTEN wins; an error when neither is set
if err != nil {
	fmt.Fprintf(stderr, "myplugin: %v\n", err)
	return 2
}
ln, cleanup, err := listener.Open(addr) // a socket readable by its owner only, or TCP
defer cleanup()
slog.Info("listening", "addr", ln.Addr().String()) // the port chosen for :0
```

The SDK's tests fail a plugin here whose `-listen` has a default or that opens its own listener.

A container's health check cannot reach a plugin's `/_kigumi/health` without its token, so a plugin has a `-probe` flag: run in the container, the plugin's binary asks the plugin serving on its own address, with its own token, and exits 0 when it is ready. `listener.Probe` does all of it:

```go
probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
// ... after listener.Address:
if *probe {
	return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr) // 0 ready, 1 not, and why on stderr
}
```

## `envfile`

Platforms hand secrets to a container as files, such as a Kubernetes Secret volume or a Compose secret, and many forbid them in the environment, where `docker inspect` and `/proc` show them. `envfile.Getenv` wraps `os.Getenv` so that `KIGUMI_TOKEN`, when not set, is read from the file `KIGUMI_TOKEN_FILE` names, without its trailing newline. Only secrets are read this way; a variable set directly wins.

```go
func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}
```

The SDK's tests fail a plugin here without `-probe` or `envfile`.

## `route`

Core counts each plugin's requests by route in `kigumi_requests_total`, and names their spans, when the plugin names, in `X-Kigumi-Route`, the pattern that answered, never a path holding ids. `route.Named` does that for a `ServeMux`; a plugin whose pages and API are routed by hand behind a catch-all uses `route.Hand`, which names API calls by the plugin's own OpenAPI document (`route/openapi`), so the document is the one list of routes:

```go
// in server.go
var apiRoutes = openapiroute.MustPaths(openapiDoc)

route.Hand(s.mux, apiRoutes, mountPrefix).ServeHTTP(w, r) // in ServeHTTP, after the token check
// or, where ServeHTTP dispatches by hand:
route.Page(w, r, mountPrefix(r), apiRoutes)
```

A call to `/api<mount>/...` is named by its OpenAPI path (`GET /workflows/{namespace}/{name}/gate`), assets under `<mount>/assets/` or `<mount>/-/assets/` as `GET /assets/{file...}`, and every other page as `GET /{page...}`; `route.Set(w, name)` names one by hand. `openapi.Check` sends a handler one request per documented operation and lists those not named as the document says; call it in a test (see `workflows/routes_test.go`). Core counts 64 routes of a plugin apart and the rest as `other`, and removes the header before the client sees it.

## `metrics`

A plugin whose manifest has `telemetry.metrics` serves Prometheus metrics at `GET /_kigumi/metrics`; core reads them each time its own `/_kigumi/metrics` is read, at most 2 seconds, and serves them with a `plugin` label. `metrics.Registry` names them after the plugin's default name and serves them:

```go
// in newServer:
s.metrics = metrics.New("workflows") // names start workflows_
s.gateAnswers = s.metrics.Counter("gate_answers_total", "Run gate answers, by reason.", "reason")
s.gateSeconds = s.metrics.Histogram("gate_seconds", "How long the gate takes to answer.", nil)
s.mux.Handle("GET /_kigumi/metrics", s.metrics.Handler())

// in the manifest, so a plugin run under another name keeps its names:
"telemetry": map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix("workflows")}},

// as it happens:
s.gateAnswers.WithLabelValues(reason).Inc()
metrics.Observe(r.Context(), s.gateSeconds, time.Since(start).Seconds()) // with the trace as its exemplar
```

Observe histograms with `metrics.Observe` and the context of the work, the request's or the event's: a value observed in a sampled trace carries its `trace_id` as an exemplar, which core asks for (in protobuf) and serves on, so a slow bucket on a dashboard opens the trace that put a value in it. A trace not sampled carries none, as the collector did not keep it. Plain `Observe` is for work in no trace, such as a queue's own wait. `Handler` answers the protobuf core asks for by itself.

Core serves a plugin's own names, those starting with its prefix and `_`, and the shared families every plugin may serve, the SDK's packages' among them; it drops any other name, counted in `kigumi_plugin_scrape_dropped_total` with `reason="foreign"` or `"reserved"`. Both lists are core's `spec/metrics`, which the [plugin protocol](../../kigumi/spec/plugin/openapi.yml) names at `GET /_kigumi/metrics` for plugins not written in Go, and `plugintest` fails a plugin's tests on a name it may not serve, or on its own names without `telemetry.metrics.prefix`.

`New`, `Prefix`, `Counter`, `Gauge`, `GaugeFunc` and `Histogram` panic on what core would drop or rename: a plugin name whose names could be a shared family's (`workflow` would make `workflow_runs_*`, `http` would make `http_client_*`) or a reserved one's (`kigumi_`, `go_`, `process_`, `promhttp_`, `scrape_`), a name or label that is not lower-case words joined by `_`, a `plugin` label (core's) and a name registered twice. One binary run as several plugins keeps its names; core's `plugin` label tells them apart. Keep labels bounded, such as a reason or a kind, never a user, an entity or a run: core takes at most 2,000 series a plugin. Count as things happen; the handler answers with what is counted, never by working it out then. The exception is `GaugeFunc`, for a level kept elsewhere, such as a queue's depth: its function is called on each read, so it must be quick and take no lock held long.

List every metric in a table of the plugin's README, a row starting with its name in backticks, and tie it in a test, so the README says what the plugin serves:

```go
func TestMetricsDocumented(t *testing.T) {
	readme, _ := os.ReadFile("README.md")
	missing, extra := metrics.Undocumented(newServer("t").metrics, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}
```

### The SDK's metrics

The SDK's own packages keep metrics of their own, which every `Handler` serves with the plugin's, and `metrics.Handler()` serves alone, for a plugin with none of its own (`GET /_kigumi/metrics` and `telemetry.metrics` all the same). They are named the same in every plugin, with no prefix, as Kubernetes' and OpenTelemetry's are, so one query covers every plugin by core's `plugin` label, and the dashboards made for those names read them. A plugin's README does not list them: this table does, and a test fails when the SDK serves a metric it does not list.

| Metric | Type | Labels | What |
|---|---|---|---|
| `http_client_request_duration_seconds` | histogram | `http_request_method`, `server_address`, `server_port`, `http_response_status_code`, `error_type` | Each call made through `logs.Transport`, to core or anything else (an engine, an IdP, a webhook), timed to its response's headers: OpenTelemetry's `http.client.request.duration`. `error_type` is the status code of an answer of 400 and up, or `timeout`, `canceled`, `dns`, `connection` or `_OTHER` for a call that got none |
| `informer_lists_total` | counter | `informer`, `reason` (`start`, `gone`, `resync`), `result` (`success`, `error`) | Lists of the owner's state: the first, after the watch's version left core's window, and each resync |
| `informer_events_total` | counter | `informer` | Events heard on the watch and handed on |
| `informer_watching` | gauge | `informer` | 1 while the watch stream is open |
| `informer_last_sync_timestamp_seconds` | gauge | `informer` | When the informer last listed, as Unix seconds: how stale its cache can be |
| `controller_reconcile_total` | counter | `controller`, `result` (`success`, `requeue`, `error`) | Reconciles; `error` includes panics |
| `controller_reconcile_panics_total` | counter | `controller` | Reconciles that panicked |
| `controller_reconcile_duration_seconds` | histogram | `controller` | How long a reconcile takes |
| `workqueue_depth` | gauge | `name` | Keys waiting now, not those due later |
| `workqueue_adds_total` | counter | `name` | Keys queued |
| `workqueue_retries_total` | counter | `name` | Keys queued again, with backoff, after a failure |
| `workqueue_queue_duration_seconds` | histogram | `name` | How long a key waits before a worker takes it |
| `tracing_spans_exported_total` | counter | | Spans sent to the collector |
| `tracing_spans_failed_total` | counter | | Spans the collector did not take, and so lost |
| `workflow_runs_started_total` | counter | `trigger` (`manual`, `schedule`, `retry`, `rerun`, `api`, `other`) | Runs a workflow.v1 engine started, kigumi's or not: [`workflowruns`](#workflowruns)'s `RunStarted` |
| `workflow_runs_finished_total` | counter | `result` (`succeeded`, `failed`, `cancelled`, `skipped`) | Runs that finished; `skipped` is a run its gate or precondition kept from starting: `RunFinished` |
| `workflow_run_duration_seconds` | histogram | `result` | How long a finished run took, start to finish, up to a day; skipped runs are not timed |
| `notify_channel_deliveries_total` | counter | `result` (`sent`, `duplicate`, `rate_limited`, `retry`, `rejected`) | Deliveries a notify-channel.v1 channel was asked to make: [`notifychannel`](#notifychannel)'s `Delivered` and `Sending`. `retry` and `rate_limited` are tried again by notifications; `rejected` never is |
| `notify_channel_send_duration_seconds` | histogram | `result` (`sent`, `rate_limited`, `retry`, `rejected`) | How long sending takes, to the mail server, webhook or other end |
| `workflow_runs_active` | gauge | `status` (`queued`, `waiting`, `running`) | Runs not finished now: `SetActive` |

The `workflow_*` metrics are served only by engines, which import `workflowruns`; they have no label for the Workflow, which would make series for each, so a Workflow's own runs are the engine's to show. An informer is named by `InformerOptions.Name` (`catalog` for `catalog.Watcher`'s), a controller and its queue by the name given to `controller.New`. Labels stay bounded: a server's address, never a URL's path.

## `pager`

```go
page, size := pager.Parse(r.URL.Query(), 50)
matches := filter(all) // the whole list, filtered
p := pager.Pager{Page: page, Size: size, DefaultSize: 50, Total: len(matches),
	Path: r.URL.Path, Query: r.URL.Query(), Label: "Pages of entities"}
rows := matches[min((page-1)*size, len(matches)):min(page*size, len(matches))]
p.Count = len(rows)
// in the template: {{.Pager.HTML}}
```

The markup is `pager.js`'s, with links for pages, so a page can be
bookmarked and read without JavaScript. Links keep the query's filters and
set `page` and `limit`; the Rows choice submits itself with the shell
(`data-k-autosubmit`). A test holds its words and pages to `pager.js`.

## `timezone`

```go
timezone.Format(t, timezone.Org())   // "Jan 19, 2027, 09:00 CET": kigumi.yml's zone
timezone.FormatDate(t, loc)          // "Jan 19, 2027": the date where the reader is
loc := timezone.Load(profileZone, timezone.Org()) // a person's or group's zone, else kigumi.yml's
```

Text written once for everyone, such as a status message, uses
`timezone.Org()`, kigumi.yml's `timezone` (`KIGUMI_TIMEZONE`, UTC when
unset). A notification doesn't format its times: it sends them as notify.v1
`timestamps` and names them in its text (`{expires}`, `{expires|date}`), and
the hub writes each in its reader's zone with `Fill`. Zones are IANA names,
so summer time follows their rules, and the zone is always written. The
package embeds the zone data for hosts without it. API fields, events and
logs stay UTC and never go through here.

## `editurl`

```go
p, err := editurl.Parse(cfg.EditURL, "branch", "line") // {path} and the placeholders this source fills
if err != nil {
	return fmt.Errorf("invalid editUrl: %w", err)
}
doc.EditURL = p.Expand("catalog/teams/org.yaml", map[string]string{"branch": "main", "line": "12"})
```

A pattern must be an `http` or `https` URL without credentials, contain
`{path}`, and have its placeholders after the host. Values keep their slashes
and are otherwise escaped, so they are safe in the path and in the query.

## `credential`

```go
type hostConfig struct {
	Read credential.Config `json:"read"` // read: {source: token, token: {file: api}}
}

var readUse = credential.Use{Sources: []string{credential.Token}}

if err := c.Read.Check("hosts."+c.ID+".read", readUse); err != nil {
	return err
}
if c.Read.Set() {
	token := readFile(secretsDir, c.Read.TokenFile())
}

// The config schema's part, from the same Use:
"read": credential.Schema("The host API's read-only credential", readUse, map[string]string{
	credential.None:  "public repositories are read anonymously",
	credential.Token: "a read-only token",
}),
```

A credential is a union, as Kubernetes has them: `source` says where it
comes from, and that source's block holds its fields. Each credential says
which sources it takes. `Check` refuses another source, another source's
block, and a token file that is a path. A source added here later is a
block of its own, so config that worked keeps working.

## `entitytemplate`

```go
// When the config is read: a template an admin wrote is checked once.
t, err := entitytemplate.Parse(cfg.Labels["service"])
if err != nil {
	return fmt.Errorf("labels.service: %w", err)
}

// For an entity: ok is false when it has no value for a field of t.
var e entitytemplate.Entity // as catalog.v1 answers it; embed it in your own type
v, ok := t.Expand(&e, nil)
```

`Parse(s, entitytemplate.Values)` also takes `{values.<field>}`, filled from
the map `Expand` is given. The fields and pipes (`{values.SERVICE|name|slug}`)
are listed in [Expressions](../guides/expressions.md#templates), made from
`Fields` and `Pipes`.

## `celx`

```go
env, err := cel.NewEnv(append(celx.Options(), cel.Variable("entity", cel.DynType))...)
prog, err := env.Program(ast, cel.CostLimit(celx.CostLimit))

// For each evaluation: tier reads the Environments the plugin has.
vars, err := cel.FunctionVars(map[string]any{"entity": e},
	map[string]cel.LateBoundFunction{celx.TierFn: celx.TierBinding(envTier)})
out, _, err := prog.Eval(vars)
```

`Options` are the functions every kigumi expression has: CEL's standard
ones, its strings extension at a fixed version, `ref(s, defaultKind)`, which
normalizes an entity ref as catalog.v1 does, and `tier(e)`, an entity's
tier from its Environment, or `tier(s)`, that of the Environment a ref
names. Every plugin that takes CEL builds on them, so they mean the same in
permission-rbac's policies and catalog-validation's rules; the
[guide](../guides/expressions.md#functions) lists them, from a test. `envTier` answers the tier of the Environment a full ref names, or why
it cannot: the plugin fetches the catalog's Environments only while an
expression calls `tier`.

## `entitymatch`

```go
// In the config: a match the admin wrote, checked and in the configSchema.
if err := cfg.Match.Check(); err != nil {
	return fmt.Errorf("invalid match: %w", err)
}
schema["match"] = entitymatch.Schema("Entities that get the tab")

// Serving the extensions: send not only to a catalog that applies it.
m := cfg.Match.Exclude(entitymatch.Match{Kinds: []string{"Documentation"}})
if !entitymatch.Supports(r, "not") { /* leave the tab out, or fall back */ }

// On the plugin's own API: the same rule the catalog applies.
e, err := entitymatch.FromJSON(raw) // a catalog.v1 entity; set e.Tier and e.Problems when selectors may ask
ok := m.Matches(e)                  // me and my-groups select nothing without a user:
ok = m.MatchesFor(e, &entitymatch.Identity{Ref: "user:default/alice", Groups: groups, Parents: parents})

// The query-string form (kind, type, owner, label=k=v, relation=type:target...):
q := m.Params()
m, err = entitymatch.FromParams(r.URL.Query())
```

`Match` is the selector of `kigumi/spec/catalog/selector.yml`; its reference is
"Entity selectors" in kigumi's `docs/catalog-entities.md`. `Check` validates
against that schema and refuses `filter` (CEL) and a `not` entry that is empty.
`CheckWithFilter` is `Check` for a caller that applies filters, with the entity as
the user may see it: it takes one, compiled once and kept (at most 256 are), and
says why a filter that does not compile or give a bool is not valid. `Matches` and
`MatchesFor` evaluate it over `entity` and `user` (null without `who`), failing
closed: an error, a cost over `celx.CostLimit` or a non-bool selects nothing.
`Entity.EnvTier` serves the filter's `tier`. `HasFilter` and `WithoutFilters` let a
caller narrow down first and apply the filter later, on the user's view of what is
left. `Schema` is the core schema, for a configSchema.
The caller sets what the catalog computes and the JSON does not hold: `Entity.Tier`
and the problem counts. `not` and `filter` have no query form, so that a page
cannot bring CEL into a request's parameters.

An extension's answer depends on the catalog's `Kigumi-Match` header, so make
its ETag depend on it too.

## `oidc`

```go
keys := &oidc.KeySet{Client: httpClient}
j, err := oidc.ParseJWS(raw) // header, payload and signature
if err == nil {
	err = keys.Verify(ctx, jwksURI, j) // by the key j names, RS/PS/ES only, never HS* or none
}
```

What auth-oidc checks sign-ins with and auth-token checks the CI tokens it
exchanges with. `KeySet` keeps a JWKS for `KeysTTL` (an hour), fetches it
again at once when a token names a key it lacks, at most every `MinRefetch`
(so a flood of made-up key ids cannot make it hammer the issuer), and keeps
the keys it had when a fetch fails. `CheckEndpoint` refuses an issuer's
endpoint unless it is https, or http to this host. Checking the claims (issuer,
audience, times) is the caller's: what they must be differs between a
sign-in and an exchange. `oidctest` makes RSA and EC keys, their JWKS, and
signed tokens, for tests of either.

## `teamsecret`

Entities name secrets, never hold them: an OutgoingWebhook's `signingSecret: dev-hooks`. A plugin that reads such secrets reads them from the **owner group's folder** of its `secretsDir`, so a team can only name its own, and can't point another team's token at its endpoint:

```go
// secretsDir/default/dev/dev-hooks, for an OutgoingWebhook owned by group:default/dev
v, err := teamsecret.Read(c.SecretsDir, ownerRef, "dev-hooks")
ok, _ := teamsecret.Exists(c.SecretsDir, ownerRef, "dev-hooks") // for validators: presence only
```

The platform fills each folder, such as a Kubernetes Secret per team mounted at `<namespace>/<group>`, or Vault agent writing there. Errors name the secret and the folder, never what it holds. A shared entity still uses its owner's folder. Secrets a plugin's own config names (`credential`) stay in `secretsDir` itself: they are the platform's.

## `glob`

```go
glob.Match("*-prod", "payments-prod")    // true
glob.Match("*-prod", "payments-prod-eu") // false: the pattern is the whole value
```

Take it for any selector whose values may be patterns, as the catalog's page
layouts and catalog-validation's rules do, so a pattern means the same
everywhere. Say in your docs whether a missing field matches: kigumi's
selectors match none, not even `*`.

## `picker`

```go
mux.HandleFunc("GET /_kigumi/cap/picker.v1/pickers/{id}", func(w http.ResponseWriter, r *http.Request) {
	if _, ok := picker.RequireIdentity(w, r); !ok { // 401: a picker's answer is for a user
		return
	}
	req, err := picker.ParseSuggest(r) // q, limit (10 by default, at most 50), cursor, and the picker's own Params
	if err != nil {
		picker.Reject(w, err) // 400 bad_param, with the contract's error body
		return
	}
	picker.WriteAnswer(w, picker.SuggestPage{Items: []picker.Suggestion{{Value: "aws/eu-west-1", Label: "Europe (Ireland)"}}})
})
```

`Suggestion`, `Badge`, `Detail`, `SuggestPage`, `LookupItem` (`Found`, or `Missing` for a value that does not exist or that the user may not see, which lookup does not tell apart), `Picker`, `Param` and `Error` are the schemas of [`picker.v1`](../../kigumi/spec/capabilities/picker.v1/openapi.yml), and `ParseLookup` reads a lookup with the contract's limits (1 to 50 values of up to 512 characters). A test ties each type's fields and each limit to the contract, so a provider that uses them answers as it says. `Reasons` turns a batch permission check of a page of suggestions into their `disabled` text, `NotPermitted` for a denied one and `PermissionsUnavailable` for all of them when the check could not be answered. What to suggest, and to whom, is the provider's: it checks `Params` against what its listing declares. [Pickers](../guides/pickers.md#writing-a-provider) shows a whole provider, which the package also runs as its example, and one in Node.

## `workflowfields`

```go
fields, err := workflowfields.Parse(workflow.Spec) // spec.fields; an error is the Workflow's
cx := workflowfields.Context{Workflow: workflowFull, Target: targetFullOrNil} // for requires
got, problems, err := workflowfields.Resolve(ctx, fields, values, catalogClient, authzClient, identity, cx)
// problems by field -> invalid_values; err is a catalog or permission check that
// cannot answer: refuse the run. got.Values are the full refs to send,
// got.Refs/got.Entities go in context.entities, got.Context is context.fields,
// both in full (see catalog's Read).
```

A field with `where` is filled in per run: `field.Selector(target, values)` (target an `*entitytemplate.Entity`, nil for none) gives the merged selector the picker and `Resolve` both use, and what it waits on (`waitingOn`, with `workflowfields.Target` for the run's entity); `Order` and `Parse` refuse fields that depend on each other in a circle, and `Find` takes the selector to ask with. `entitytemplate` gains `Fields`, `Sole` and `ExpandWith`, and `picker.SuggestPage` a `Notice`.

A field with `requires` has every value checked, in one `AllowedBatch` call as the
user, by `Field.Check`, which the workflows picker asks the same way, so the form and
the engine ask one question; a denied value is the problem `workflowfields.Denied`.
An engine resolves the fields when it starts a run and again wherever it
retries or reruns one, from the values the run kept, so a policy sees the
same entities each time. A ref without a kind takes the field's first kind,
one without a namespace `default`.

## `workflowruns`

```go
perm, ok := workflowruns.Permission(workflowruns.ActionRetry) // workflow.run.start
var ents workflowruns.Entities                                // once each by ref, in order
ents.Add(ref, raw)
cx := workflowruns.Context(labels, target, &ents, fields.Context) // labels "k=v"
page := workflowruns.Page(workflowruns.Lines(content), nil)        // the tail; or &offset
```

Every engine checks an action with the same permission and the same context
(`labels` always; `target`, `entities` and `fields` when there are any), so a
policy answers alike whichever engine ran. `Page` gives at most `MaxLogLines`
lines, each cut at `MaxLineBytes` on a character boundary, with `from`
0-based as workflow.v1 says. A test ties the statuses, actions and limits to
workflow.v1's openapi.yml.


The engines' runs are counted the same way, for `workflow_*` among [the SDK's metrics](#the-sdks-metrics): `RunStarted(trigger)` once for each run the engine starts, `RunFinished(status, skipped, took)` once when it finishes, and `SetActive` with the statuses of the runs not finished, each time the engine looks. `Triggers` is workflow.v1's `RunInfo.trigger`, tied by a test.

## `notifychannel`

```go
start := time.Now()
err := send(ctx, msg)
notifychannel.SendingContext(r.Context(), start, notifychannel.Sent) // or Retry, Rejected; its time carries the trace as an exemplar
notifychannel.Delivered(notifychannel.Duplicate)  // ended without sending: Duplicate, RateLimited, Retry
```

A notify-channel.v1 channel counts each delivery once, by how it ended, so `notify_channel_*` among [the SDK's metrics](#the-sdks-metrics) answer alike for email, webhooks and any channel to come, told apart by core's `plugin` label.

## `auditsink`

```go
var plugin = auditsink.Plugin{Name: "audit-sink-x", Version: "0.1.0", Title: "Audit to X",
	ConfigSchema: configSchema, Configure: configure}

func main() { os.Exit(auditsink.Main(plugin, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)) }

func configure(raw []byte) (auditsink.Keeper, error) { ... } // Keep, Check, Close
```

- `Main` serves the manifest, `/_kigumi/config`, health and `audit-sink.v1`'s events; a plugin writes only its `Keeper`.
- Batches reach `Keep` checked: from core only, one instance, seqs in order with no gap. `Keep` returns nil only once the batch is kept; an error answers 503 and core sends it again.
- `Check` runs each minute and after each batch fails. Its result is the health condition `SinkReachable`, shown but not gating: core keeps sending, so the sink catches up once the place is back.
## `catalog`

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
	// Something missing may be in a source the catalog has not read yet:
	// do not act on its absence (defaults, denials); wait or answer 503.
}
```

The catalog may answer before every source has, such as while a git source
still clones, and says so with `complete: false`. `List` pages through a kind,
as the plugin or, with an `X-Kigumi-Identity` token, as that person, and
reports whether every page was complete; a kind the catalog does not load is
none, completely. No catalog installed is `catalog.ErrNoCatalog`: none for some
plugins, a misconfiguration for others, such as one reading policies from it. `Cache` keeps the last complete answer: an
incomplete one replaces only another incomplete one and is asked again after
`Retry`, so a catalog that restarts takes nothing away.

### Hearing changes at once

The catalog tells core's event hub which entities changed (`catalog.entity.changed.v1`, see catalog.v1). A `Watcher` hears them and calls what is registered for their kinds, so a plugin sees a change in moments instead of when its cache expires:

```go
// manifest: "events": {"subscribes": ["catalog.entity.changed.v1"]}
w := catalog.NewWatcher(core, token, catalog.WatcherOptions{})
hooks.Watch(w, "outgoingwebhook.notify.kigumi") // the cache reads again at its next Load
w.On([]string{"Policy"}, func(c catalog.Change) { kick() }) // or wake a loop
go w.Run(ctx)
```

A change carries the trace of the work that made it, as the event did, so work it queues joins that trace: `c.Context(ctx)` is ctx in it, for `logs.Internal` or `controller.EnqueueTraced(c.TraceParent, key)`. A loop that one kick wakes for many changes keeps the latest kick's trace for its next pass, as workflow-dagu's status does.

Kinds are named as a `Query` names them: a kind ref, or a bare kind name, which matches the kind in every group. Handlers also hear `Relist` when the watcher may have missed changes (when it starts, after core restarted, every resync), and a change `Many` when the catalog changed more than 500 entities at once: read the kind again. Events are hints, so keep the cache's TTL or the loop's interval as the safety net; `Invalidate` keeps what the cache holds until the next read, so a failed read loses nothing. Handlers run in order on the watcher's goroutine and must not block.

### Reporting status on entities

A plugin that acts on catalog entities reports what it observes about each through `entity-status.v1`, and the catalog shows it on the entity's page, as a Kubernetes controller writes an object's status:

```go
// manifest: "optional": ["entity-status.v1"]
st := catalog.NewStatusReporter(core, token)
go st.Run(ctx)
st.Report("outgoingwebhook.notify.kigumi:default/dev-chat",
	catalog.Condition{Type: "Ready", Status: "False", Reason: "SecretMissing", Message: "Secret dev-hooks cannot be read"})
st.Remove(ref, "Delivering") // drop conditions no longer observed
st.Clear(ref)                // when the plugin no longer acts on it
```

A False condition's `Severity` says whether the entity's page counts it as a problem: `SeverityError` (the default), `SeverityWarning`, or `SeverityInfo` for one that is not, such as a schedule off now or one paused on purpose. `Report` sets the conditions it is given, each replacing the one of its type, and keeps the others, as Kubernetes' `SetStatusCondition` does; the catalog gets them all at each send, since a report replaces everything the plugin said of the entity. `Report`, `Remove` and `Clear` never block: `Run` sends each entity's latest conditions once, skips what the catalog has already, tries again while it is away, and sends everything again every two minutes (`WithStatusResend`), since the catalog keeps statuses in memory. Whoever may read the entity sees the message: never a secret, a secret's path or a URL the entity does not show. The catalog keeps `lastTransitionTime`, marks a status stale when the entity changes after it, and forgets it with the entity.

### Reading for a permission check

```go
e, err := cc.Read(ctx, "component:default/receipts", identity)
if errors.Is(err, catalog.ErrNotFound) { /* they may not read it: 404/422 */ }
check := authz.Check{Permission: "x.y.z",
	Resource: &authz.Resource{Type: "catalog-entity", Ref: ref, Attributes: e.Full},
	Context:  map[string]any{"target": e.Full}}
// Show the person e.AsUser, and fill their values from it.
```

The closed catalog leaves out of what a person reads the refs to entities
they may not read, such as a production service's `spec.environment`. A
policy given that view would judge what they can see rather than what is
true, and let past a change freeze anyone kept out of the Environments.
So an entity in a permission check, as resource attributes or in the
context, is read by `Read`: as the person, to decide whether they may use
it at all, then as the plugin, in full. The full entity goes to the
permission check only, never into what they can read.
