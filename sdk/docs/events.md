# Events and background work

An event says that something changed. It never carries the new state, so a lost one does no harm: watchers list again. [Events](../../../kigumi/docs/plugins/events.md) explains this model and the manifest.

| You want to | Use |
|---|---|
| Tell others about a change | [`Publisher`](#publish) |
| Hear about others' changes | [`Informer`](#watch), with a [`controller`](#controller) |
| Hear about catalog entities | [`catalog.Watcher`](catalog.md#hear-changes-at-once) |
| Never lose an event | [`eventlog`](#eventlog) |
| Take webhooks and handle them later | [`spool`](#spool) |

## `events`

### Publish

Save the change first. Then:

```go
pub := events.NewPublisher(os.Getenv("KIGUMI_CORE"), os.Getenv("KIGUMI_TOKEN"))
go pub.Run(ctx) // sends the queue, and what is left when ctx ends

// after saving:
pub.PublishContext(r.Context(), events.Event{Type: "notifications.inbox.changed.v1", Subject: user, To: []string{user}})
```

`PublishContext` puts the request's trace on the event. Without a request, use `Publish`.

Publishing never blocks or fails your change. It queues the event, and `Run` sends the queue in order, up to 500 at a time:

- **Core is away, busy or doesn't know the plugin yet:** it waits and tries again. It honours `Retry-After`.
- **Core refuses the event,** such as for an undeclared type: it drops it and logs an error.
- **More than 10,000 events wait** (`WithMaxQueue`): it drops the oldest.

### Watch

An `Informer` lists the owner's state, then watches for changes:

```go
ctl := controller.New("greetings", func(ctx context.Context, key string) (controller.Result, error) {
	g, err := owner.Get(ctx, key) // the current state, not what the event said
	if errors.Is(err, errNotFound) {
		return controller.Result{}, forget(ctx, key)
	}
	if err != nil {
		return controller.Result{}, err // tried again later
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
	OnEvent: func(ev events.Received) { ctl.EnqueueTraced(ev.TraceParent, ev.Subject) }, // keeps the trace
})
go inf.Run(ctx)
go ctl.Run(ctx)
```

Name the types in your manifest's `events.subscribes` too.

- **`List`** runs first, after a gap, and every 10 minutes (`Resync`, ±10%; negative for never). So a missed event fixes itself.
- **`OnEvent`** must return quickly. Queue a key, and do the work elsewhere.
- **After a disconnect** it goes on from where it was. It waits 500 ms at first, and at most 30 seconds. When its position is gone (`410`), it lists again.
- **`401` and `403`** are tried again: the plugin can be new to core. A `403` is logged as an error once.
- **`HasSynced`** is true once `List` has worked. **`Live`** is true while the stream is open.
- **Your own `HTTP` client** must have no `Timeout`. A stream lasts minutes.

**To go on after a restart without listing,** keep the version `OnVersion` gives you, and pass it back as `ResourceVersion`. You get it once `OnEvent` has returned for every event up to it.

**To send events out of kigumi,** set `Exportable`. You then hear every type that can leave kigumi, with its data, instead of your subscriptions. kigumi.yml must allow it (`plugins[].exportEvents`).

## `controller`

A controller brings one thing at a time to the state it should have. The [example above](#watch) has one. Your function gets a key, reads the current state, and makes what is needed so.

**Write it so that running it twice changes nothing.** A key can come late, twice, or without an event, since every resync queues all keys. So never rely on what an event said.

- **A failure** is an error or a panic. The key is tried again after 100 ms, doubling up to 5 minutes, ±10% (`BaseBackoff`, `MaxBackoff`).
- **`Result.RequeueAfter`** runs a successful key again later, such as to check on something slow.
- **`Workers`** is how many keys run at once. Two workers never have the same key.
- **`Run`** ends when its context does, after the work in progress.
- **`Stats`** counts reconciles, errors and panics, and keeps the last error. Use it for a health condition.

`Queue` is the queue underneath, if you write your own loop. It behaves like client-go's:

- A key that already waits is not added again.
- A key added while a worker has it, between `Get` and `Done`, is queued again after `Done`.
- `AddRateLimited` adds it after its backoff, `Forget` resets that, and `AddAfter` adds it later.
- After `ShutDown`, `Get` tells you to stop.

## `eventlog`

Use this for events that must not be lost, such as those you made from a webhook you already accepted. It writes them to your [store](running.md#store) first:

```go
var migrations = store.Join(own, eventlog.Migrations) // its tables, beside your own

log := eventlog.New(db, 24*time.Hour, time.Now)
go log.Publish(ctx, events.NewPublisher(core, token), eventlog.PublishOptions{})

taken, err := log.Append(ctx, []eventlog.Event{{ID: id, Type: "scm.push.v1", Subject: repo, Time: now, Data: data, Key: key}},
	eventlog.Limits{Bytes: 256 << 20, DropOldest: true})
page, next, err := log.List(ctx, cursor, 100, nil) // eventlog.ErrGone is a 410
```

- **`Append`** returns once the events are kept. It leaves out any whose `Key` it already has, so a webhook sent twice makes one event.
- **`Publish`** sends them to core in order, and remembers how far it got. Of several replicas, one publishes at a time.
- **`List`** answers a contract's `listEvents`.
- **`DropOldest`** makes room by dropping events core already has. Without it, a full log refuses new ones with `ErrFull`.
- **`PublishOptions.Shorten`** cuts an event's data when it is over core's 16 KiB (`MaxData`). Core refuses it otherwise.

## `spool`

Accept a webhook at once, and handle it later. Each one is in your [store](running.md#store) before you answer the sender:

```go
var migrations = store.Join(own, spool.Migrations) // its table, beside your own

sp := spool.New(db, 10000)
go sp.Work(ctx, repositoryOf, makeEvent)

err = sp.Put(ctx, &spool.Item{ID: spool.SafeID(delivery), Lane: host.ID, Received: now, Body: body}) // any error is a 503
```

**Lanes** keep a slow sender from holding up the others. A lane is one git host or registry. Each is handled on its own, oldest first. Of several replicas, one handles them at a time.

What `makeEvent` returns decides what happens next:

| Returns | Then |
|---|---|
| `nil` | The item is done. |
| `*spool.Later` | It waits, with others of its group, here the same repository. |
| Any other error | The whole lane waits. |

After a stop, an item can be handled a second time. Give the events you make from it a `Key`.
