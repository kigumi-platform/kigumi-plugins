# Run a plugin

These packages make a plugin run well under core: where it listens, how it reports health, and how you follow what it does. What core expects is in [Running a plugin](../../../kigumi/docs/plugins/running.md).

## `listener`

Never fix an address in your code: another plugin could have the same. Core gives a managed plugin its own socket in `KIGUMI_LISTEN`. Someone who runs the plugin alone gives `-listen`.

```go
listen := flags.String("listen", "", "address to serve on when run on its own; core gives a managed plugin a socket of its own")
probe := flags.Bool("probe", false, "ask this plugin, serving on its address, whether it is ready, and exit 0 if so; for container health checks")
// ...
addr, err := listener.Address(*listen, getenv) // an error when neither is set
if err != nil {
	fmt.Fprintf(stderr, "myplugin: %v\n", err)
	return 2
}
if *probe {
	return listener.Probe(addr, getenv("KIGUMI_TOKEN"), stderr) // 0 ready, 1 not, and why on stderr
}
ln, cleanup, err := listener.Open(addr) // a socket only its owner can read, or TCP
if err != nil {
	fmt.Fprintf(stderr, "myplugin: %v\n", err)
	return 1
}
defer cleanup()
slog.Info("listening", "addr", ln.Addr().String()) // the port chosen for :0
```

- **`KIGUMI_LISTEN`** wins over `-listen`.
- **`-listen 127.0.0.1:0`** takes any free port.
- **`-probe`** is for a container's health check. That check can't ask `/_kigumi/health` itself, since it has no token. The plugin's own binary asks the running plugin instead.

The SDK's tests fail a plugin in this repository that has a default for `-listen`, opens its own listener, or lacks `-probe`.

## `buildinfo`

Every manifest needs a version. `buildinfo` takes it from the build, so nobody has to change it for a release:

```go
"version": buildinfo.Version(),
```

| How the plugin was built | Version |
|---|---|
| `go install example.com/plugin@v1.4.0` | `v1.4.0` |
| `go build` in a checkout | `dev+b20082e`, the commit, with `-dirty` for changes that weren't committed |
| `go build` without git, such as in a container | `dev` |

In a container build, set it yourself:

```sh
go build -ldflags "-X kigumi.sadman.xyz/kigumi-plugins/sdk/go/buildinfo.version=v1.4.0"
```

Admins see it on the Status page. It also warns them when replicas run different versions.

## `memlimit`

Go doesn't look at the memory limit of its container. `listener.Open` calls `memlimit.Follow` for you, which has Go free memory more often near that limit. You only call it yourself if you don't use `listener`:

```go
memlimit.Follow() // before you load anything large
```

- **`GOMEMLIMIT`** wins, when it is set.
- **It isn't a cap.** Bound what you keep in memory by its size, not by how many things it is.

## `store`

Keep records in a database: a SQLite file by default, or the PostgreSQL one an administrator [sets up](../../../kigumi/docs/configuration/database.md). Your code is the same for both. Say `database: true` in the manifest, and put the schema in numbered files:

```sql
-- migrations/0001-init.sql
CREATE TABLE stars (person TEXT NOT NULL, entity TEXT NOT NULL, starred BIGINT NOT NULL, PRIMARY KEY (person, entity));
```

```go
//go:embed migrations/*.sql
var files embed.FS
var migrations = store.MustLoad(files, "migrations")

if len(args) > 0 && args[0] == "db" { // kigumi db runs it, for backups and moves too
	return store.Command(ctx, args[1:], getenv, migrations, stdout, stderr)
}
opts, err := store.FromEnv(getenv)
opts.Migrations = migrations
db, err := store.Open(ctx, opts)

err = db.Tx(ctx, func(tx *store.Tx) error {
	_, err := tx.Exec(`DELETE FROM stars WHERE person = ?`, person)
	return err
})
```

- **`Open`** changes the schema when needed. It returns also when PostgreSQL is away, and connects once it is back.
- **`ErrUnavailable`** is a database that is away. Answer `503` with the code `store_unavailable`.
- **`Size`** is how many bytes the records take, for a metric.
- **`SetCondition`** shows `StoreReady` to administrators. Give it a lower severity if the plugin works without its records.
- **`Tx`** can run your function again after a conflict, so change nothing else in it.
- **`Text`** cleans text from outside. PostgreSQL refuses some characters SQLite takes.
- **`storetest.Run`** runs a test on both databases. PostgreSQL needs `KIGUMI_TEST_POSTGRES_URL`.

### Work for one replica

A replica is one running copy of your plugin. With PostgreSQL, several replicas can share its records. Some work must happen once, or in order. `Lead` runs it on one of them:

```go
go db.Lead(ctx, "send-reminders", func(ctx context.Context) { sendReminders(ctx) })
```

When that replica stops, another starts the work. After a crash this takes up to 30 seconds. The function's context ends when the replica loses its turn, so return soon after. What it was doing then can happen twice.

Keep what such work remembers in a table. `Mirror` does it for state you hold in memory: `Load` it when the work starts, and `Save` it whole after a change. Only what changed is written.

If the work reports entity status, call the reporter's `Reset` at its end. Otherwise the old replica keeps sending its last status over the new one's.

### Keys and commands

- **`Keys`** keeps a key all replicas share, such as the one you sign cookies with. It makes the key on first use, and `Replace` makes another. A key that protects records in the same database belongs in a file instead.
- **`EnsureKeyFile`** reads such a key from a file, and makes the file when there is none. **`KeyFile`** only reads it, for a key an administrator gives you. Both refuse a key shorter than 32 bytes.
- **`Use`** opens the store for a command of your plugin, such as one that adds a user. It works while the plugin runs. People run it with `kigumi plugin exec <plugin> <command>`.

### SQL for both

Use `?` for values, `BIGINT` for whole numbers and times (`store.Nanos`), `TEXT` for JSON and `BYTEA` for bytes. If one step must differ, add `0002-search.postgres.sql` next to `0002-search.sql`.

### Change the schema

Add a file. Never edit one you released: the plugin refuses a database where it ran differently.

During an upgrade the version before still runs, so make a change in two releases: first add, then remove what nothing uses. Name a change the version before can't work with `0004-drop-old.breaking.sql`. That version then refuses the database, and can't damage it.

## `shortlived`

`shortlived` keeps what every replica of your plugin has to know for a while, such as a sign-in under way. In memory, only the replica that made it would know. It uses your [store](#store):

```go
var migrations = store.Join(own, shortlived.Migrations)

flows := shortlived.New(db, "flow", 10000) // at most about 10,000 at once
err := flows.Put(ctx, state, verifier, 10*time.Minute)
verifier, ok, err := flows.Take(ctx, state) // one replica gets it, once
```

- **`Add`** keeps a value unless there is one. Use it to refuse a token that was used before.
- **`Update`** changes a value while no other replica can.
- **`Rates`** limits how often something happens, over all replicas. While the database is away, each replica counts alone.
- **`Failures`** locks a name or an address after too many failures. Call `Begin` before you check a password, so that many guesses at once don't get past the limit.
- **`SharedKey`** refuses to serve with a key file that isn't the one other replicas have.

After an error, nothing is known. Refuse what must not happen twice, with `503`.

Keys are stored as hashes, values as they are. Don't put a password or a token in a value.

## `envfile`

Platforms hand secrets to a container as files, and many forbid them in the environment. Wrap `os.Getenv` once, in `main`:

```go
func main() {
	os.Exit(realMain(os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}
```

When `KIGUMI_TOKEN` is not set, it is now read from the file that `KIGUMI_TOKEN_FILE` names, without its trailing newline. Only the token is read this way. A variable set directly wins.

The SDK's tests fail a plugin in this repository without it.

## `health`

Set a condition when something changes, and answer core's health check with them. [Health](../../../kigumi/docs/plugins/health.md) explains what to report and when to be ready.

```go
// in newServer: only these decide whether the plugin gets traffic.
s.health.ReadyWhen(health.Configured, "SourcesListed")

// wherever the state changes, such as after a sync:
s.health.Set("SourcesListed", false, "WaitingForSources", "Waiting for catalog sources")
```

```go
func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.health.SetConfigured(s.cfg.Load() != nil)
	s.health.Write(w) // 200 or 503, with the conditions
}
```

### Set conditions

- **`SetConfigured`:** every plugin reports `Configured`. One that only serves pages, such as `api-docs`, reports nothing else. A test checks this for every plugin here.
- **`Set`:** `True` or `False`, with a reason and a message.
- **`SetResult(type, err, okReason, failReason)`:** from how the latest try went, such as a fetch.
- **`SetStatus`:** any status. Use `Unknown` before the first try, with a reason such as `NothingSentYet`.
- **`SetSeverity`:** how bad `False` is. Set it once, at the start. `SeverityInfo` is for what is no problem.

`Set` moves `lastTransitionTime` only when the status changes. It panics on what core would drop: a type or reason that isn't CamelCase, or a 17th condition.

### Choose when you are ready

| Call | The plugin is ready when |
|---|---|
| none of these | No condition is `False`, except those of `SeverityInfo`. |
| `ReadyWhen(types...)` | Each of these is `True`. |
| `ReadyWhenTried(types...)` | It is configured, and each of these is `True` or `False`, no longer `Unknown`. |

Use `ReadyWhen` for what you can't serve without, such as a permission plugin's `PoliciesLoaded`. Use `ReadyWhenTried` for a source that serves what it has once its first fetch has ended.

The zero value is ready to use, from any goroutine. In `handleHealth`, never wait on a lock your work holds. Core restarts a plugin that doesn't answer.

## `logs`

Set it up once, and log with the request's context:

```go
logs.Setup(os.Stderr, os.Getenv)         // JSON lines at KIGUMI_LOG_LEVEL, as the default logger
logs.Propagate(os.Getenv("KIGUMI_CORE")) // for Transport: where core is
client := &http.Client{Timeout: 5 * time.Second, Transport: logs.Transport(nil)}
hs := &http.Server{Handler: logs.Middleware(handler)}
```

```go
slog.InfoContext(r.Context(), "entity saved", "ref", ref) // logged with request_id, trace_id and span_id
req, err := http.NewRequestWithContext(r.Context(), "GET", core+"/_kigumi/cap/catalog.v1/entities", nil)
```

You can now follow a request from core's log into the plugin's, and into the calls it makes to core.

- **`Middleware`** puts the request's id and trace in its context.
- **`Transport`** sends them on with calls to core. It adds nothing to calls to anywhere else, so one client can do both. Give it to every client that can call core.
- **`WithTraceParent`** puts a trace in a context, for work that starts elsewhere, such as an event.

The SDK's own clients use `Transport` already. `http.DefaultTransport` stays as it is.

Together they also keep your calls in time. `Middleware` reads [how long you have](../../../kigumi/docs/plugins/requests.md#how-long-you-have), and `Transport` ends a call to core a little before that. You then still have a moment to answer. The limit is gone once your answer starts.

## `core`

Use it for every call to core, and to another plugin through core:

```go
c := &core.Client{URL: os.Getenv("KIGUMI_CORE"), Token: os.Getenv("KIGUMI_TOKEN")}

var run Run
err := c.JSON(ctx, core.Request{
	Path:     core.Path("workflow.v1", "workflow-dagu", "/runs/"+url.PathEscape(id)),
	Identity: r.Header.Get(core.IdentityHeader), // leave it out to ask as the plugin
}, &run)
switch {
case errors.Is(err, core.ErrUnavailable):
	// 503: the provider is down or too slow, or its answer can't be read
case errors.Is(err, core.ErrNotFound), errors.Is(err, core.ErrForbidden):
	// 404: there is no such run, or none this person can see
case errors.Is(err, core.ErrNotInstalled):
	// no plugin provides workflow.v1
}
```

**Never treat `ErrUnavailable` as "there is none".** It means you don't know yet. Decide what people see then, and declare it in the manifest as [`whenDown`](../../../kigumi/docs/plugins/capabilities.md#when-a-provider-is-down).

- **`JSON`** reads a successful answer. Any other status is a `*core.Error`, with the status, code and message.
- **`Do`** gives you the answer whatever its status, such as a `304`.
- **`Open`** leaves the body to you, for a long log that you pass on as it comes.
- **`Providers`** lists who provides a capability, also those that are down. None installed is an empty list, not an error. `Ready` is true for a provider you can call. Your own plugin is never in it.
- **`Mount`** is where a plugin's pages are, such as `/catalog`. Use it with your own plugin's name for links in notifications.

A `GET` whose connection broke is tried once more. For a `POST` that changes nothing, such as a check, set `Repeatable` to get the same. A provider that is down or slow isn't asked again at once.

The SDK's tests fail a plugin in this repository that calls core by hand.

## `coretest`

Test that your plugin does what its `whenDown` says while another plugin is missing, down, slow or broken:

```go
func TestOutages(t *testing.T) {
	faults, url := coretest.Break(t, contracts, fakeCore.URL)
	srv := newServer(url)
	coretest.Outages(t, contracts, srv, faults, map[string]plugintest.Outage{
		"catalog.v1": {Request: func() *http.Request { return httptest.NewRequest("GET", "/docs/", nil) }},
	})
}
```

[Testing](../../../kigumi/docs/plugins/testing.md#when-a-dependency-fails) explains what it checks. Don't run such a test in parallel with others.

## `tracing`

Send your plugin's own spans, in the traces core started:

```go
logs.Setup(stderr, getenv)
logs.Propagate(getenv("KIGUMI_CORE"))
shutdown, err := tracing.Setup(context.Background(), tracing.Options{Version: pluginVersion})
if err != nil {
	slog.Warn("cannot send spans; going on without", "err", err) // tracing never stops a plugin
}
defer func() { // sends the last spans
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutdown(ctx)
}()
```

You get a span for:

- each request that `logs.Middleware` serves, named for its [route](#route)
- each call through `logs.Transport`; give it to your other clients too, such as those for an engine or a webhook
- each `controller` reconcile

Core gives a managed plugin the `OTEL_*` settings while its own tracing is on. Operators change them with `plugins[].telemetry.tracing`, or override them with `plugins[].env`. Set them yourself for an external plugin.

`Setup` does nothing without an endpoint, with `OTEL_SDK_DISABLED=true` or with `OTEL_TRACES_EXPORTER=none`. Core's `traceparent` is then passed on as it came.

`tracing_spans_exported_total` and `tracing_spans_failed_total` count the spans. They are served, at 0, also while tracing is off, so an alert on them always works.

## `route`

Tell core which route answered, so that its metrics count by route and not by path. With a `ServeMux`:

```go
route.Named(s.mux).ServeHTTP(w, r) // in ServeHTTP, after the token check
```

When you route your pages and API by hand, behind a catch-all, name the API's routes from your OpenAPI document:

```go
// in server.go
var apiRoutes = openapiroute.MustPaths(openapiDoc) // route/openapi
```

```go
route.Hand(s.mux, apiRoutes, mountPrefix).ServeHTTP(w, r)
// or, where ServeHTTP dispatches by hand:
route.Page(w, r, mountPrefix(r), apiRoutes)
```

| Request | Name |
|---|---|
| `/api<mount>/...` | Its OpenAPI path, such as `GET /workflows/{namespace}/{name}/gate`. |
| `<mount>/assets/...`, `<mount>/-/assets/...` | `GET /assets/{file...}` |
| Any other page | `GET /{page...}` |

`route.Set(w, name)` names a request yourself. In a test, `openapi.Check` lists the operations you name differently from the document. [`workflows/routes_test.go`](../../workflows/routes_test.go) shows how.

Core's side of this, with its limit of 64 routes, is in [Requests](../../../kigumi/docs/plugins/requests.md#name-the-route).

## `metrics`

```go
// in newServer:
s.metrics = metrics.New("workflows") // names start with workflows_
s.gateAnswers = s.metrics.Counter("gate_answers_total", "Run gate answers, by reason.", "reason")
s.gateSeconds = s.metrics.Histogram("gate_seconds", "How long the gate takes to answer.", nil)
s.mux.Handle("GET /_kigumi/metrics", s.metrics.Handler())
```

```go
// as it happens:
s.gateAnswers.WithLabelValues(reason).Inc()
metrics.Observe(r.Context(), s.gateSeconds.WithLabelValues(), time.Since(start).Seconds())
```

Declare them in the manifest, with a prefix that stays the same when the plugin runs under another name:

```go
"telemetry": map[string]any{"metrics": map[string]any{"prefix": metrics.Prefix("workflows")}},
```

No metrics of your own? Serve `metrics.Handler()`, and still declare `telemetry.metrics`. You then get [the SDK's metrics](../README.md#the-sdks-metrics).

### Rules

- **Keep labels small:** a reason or a kind, never a user, an entity or a run.
- **Count as things happen.** The handler only answers what is already counted.
- **`GaugeFunc`** is the exception, for a level kept elsewhere, such as a queue's depth. Core's every read calls it, so make it quick and hold no lock for long.
- **Use `metrics.Observe`** for histograms, with the context of the request or event. A slow bucket on a dashboard then opens its trace. Plain `Observe` is for work in no trace, such as a queue's own wait.

`New` and the functions that make metrics panic on what core would drop or rename:

- a plugin name that could be a shared or reserved one, such as `workflow` or `http`
- a name or label that isn't lower-case words joined by `_`
- a label named `plugin`
- a name registered twice

[Metrics and traces](../../../kigumi/docs/plugins/telemetry.md#metrics) has the reserved names and what core drops. Tests with `plugintest` fail on a name your plugin can't serve.

### List them in your README

Give each metric a table row that starts with its name in backticks, and test it:

```go
func TestMetricsDocumented(t *testing.T) {
	readme, _ := os.ReadFile("README.md")
	missing, extra := metrics.Undocumented(newServer("t").metrics, string(readme))
	if len(missing)+len(extra) > 0 {
		t.Errorf("README.md: no row for %v; a row but no metric for %v", missing, extra)
	}
}
```
