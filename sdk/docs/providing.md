# Provide a capability or a page

These packages hold what several plugins would otherwise write again: the types, limits and checks of a contract. Tests tie them to the contracts.

## `picker`

Suggest values for a form field ([`picker.v1`](../../../kigumi/spec/capabilities/picker.v1/openapi.yml)):

```go
mux.HandleFunc("GET /_kigumi/cap/picker.v1/pickers/{id}", func(w http.ResponseWriter, r *http.Request) {
	if _, ok := picker.RequireIdentity(w, r); !ok { // 401: a picker's answer is for a user
		return
	}
	req, err := picker.ParseSuggest(r) // q, limit (10 by default, at most 50), cursor, and your own Params
	if err != nil {
		picker.Reject(w, err) // 400 bad_param, with the contract's error body
		return
	}
	picker.WriteAnswer(w, suggest(req)) // a picker.SuggestPage
})
```

[Write a picker](../../guides/writing-pickers.md) has whole providers in Go and in Node.

- **What to suggest, and to whom,** is yours. Check `req.Params` against the parameters your listing declares.
- **`ParseLookup`** reads a lookup: 1 to 50 values, each up to 512 characters.
- **`Found` and `Missing`** make its answers. A value the user can't see is `Missing`, like one that doesn't exist, so the answer gives nothing away.
- **`Reasons`** turns a batch of permission checks into the suggestions' `Disabled` text. When the check couldn't be answered, it disables them all.
- **`SuggestPage.Notice`** is a sentence to show instead of rows, such as why there are none yet.

## `facts`

Offer what your plugin knows about entities, such as for scorecards ([`fact-source.v1`](../../../kigumi/spec/capabilities/fact-source.v1/openapi.yml)):

```go
src := &facts.Source{
	Facts: func() []facts.Fact {
		return []facts.Fact{{
			Name: "vulnerabilities.critical", Title: "Critical vulnerabilities",
			Description: "Critical vulnerabilities the last scan found.",
			Type:        facts.Number, Kinds: []string{"component"}, MaxAge: 48 * time.Hour,
		}}
	},
	Read: func(ctx context.Context, q facts.Query) (*facts.Answer, error) {
		return lookUp(ctx, q.Entities, q.Facts) // up to 100 entities at once
	},
}
src.Routes(mux)
```

Put `facts.Capability` in your manifest's `provides`. A scorecard's check then reads `facts.vulnerabilities.critical`.

- **Leave a fact out when you don't know it.** Its checks are then unknown. A `nil` value says that you looked and there is none.
- **`Value.ObservedAt`** is when you last knew the value to be so. After `MaxAge` it no longer counts.
- **`Failures`** names the entities you couldn't read now. People see the message, so keep addresses and secrets out of it.
- **The package checks the rest:** the request, that no person calls it, and that each value has its fact's type. It logs a wrong value and leaves it out.
- **Publish `facts.Changed`** when you learn of a change, with [`events`](events.md#events). List it in `events.provides`.

**When you look entities up one by one,** such as by asking another plugin about each, let `PerEntity` do the rest. It reads several at once and answers in time. It keeps what it read for 30 minutes, or until you say that something changed:

```go
per := &facts.PerEntity{
	// The facts of one entity, and the refs of others they were made of.
	Read: func(ctx context.Context, ref string) ([]facts.Value, []string, error) {
		return lookUpOne(ctx, ref)
	},
}
src := &facts.Source{Facts: offered, Read: per.Answer}

// When you hear that ref changed:
publisher.Publish(facts.ChangedEvents(per.Changed(ref))...)

// Reads later what couldn't be read in time.
go per.Run(ctx, func(refs []string) { publisher.Publish(facts.ChangedEvents(refs)...) })
```

Return a `facts.Away` error when your tool is down, so `Run` tries again. Return `facts.Failed` when trying again won't help. People see the text of both. Any other error is only logged, and tried again.

[Facts about entities](../../../kigumi/docs/plugins/providing.md#facts-about-entities) says how to choose good ones.

## `software`

Tell what software an image or a running service contains ([`software-source.v1`](../../../kigumi/spec/capabilities/software-source.v1/openapi.yml)):

```go
src := &software.Source{
	Authz: authzClient,
	// Set Entities instead, or as well, when you know what services run.
	Images: func(ctx context.Context, images []string) (*software.Answer, error) {
		return lookUp(ctx, images) // up to 10 at once, each as host/path@sha256:...
	},
}
src.Routes(mux)
```

Put `software.Capability` in your manifest's `provides`.

- **Leave out images that aren't yours,** such as those of a registry nobody configured. Another provider may have them.
- **`Failures`** says why you can't tell what one contains. Give a `Reason`; the package has the text for people. Set `Message` only to say it better, without addresses or secrets.
- **Answer in a few seconds.** For what takes longer, answer `software.Pending` and publish `software.Changed` when you have it. List the event in `events.provides`.
- **The package checks the rest:** the request, the permissions, and that the answer fits the contract. It sorts the software and takes duplicates out.

For `Entities`, also set `Catalog`. The package then answers only about entities the caller can read.

## `sbom`

Reads an SBOM into the software it lists:

```go
doc, err := sbom.Read(body) // or sbom.ReadFrom(r)
switch {
case errors.Is(err, sbom.ErrTooLarge): // over 32 MiB, unpacked
case errors.Is(err, sbom.ErrFormat): // not an SBOM it reads
}
use(doc.OS, doc.Software, doc.Tool, doc.Created)
```

It takes SPDX 2.2 and 2.3 and CycloneDX 1.4 to 1.7 as JSON. They can also be gzipped, or in an in-toto statement, a DSSE envelope or a Sigstore bundle.

The package doesn't check signatures. `doc.Subjects` has the digests an attestation is about: compare them with your image's.

## `findings`

Tell which security problems a tool found in an image, a service or a repository ([`security-source.v1`](../../../kigumi/spec/capabilities/security-source.v1/openapi.yml)):

```go
src := &findings.Source{
	Authz:   authzClient,
	Catalog: catalogClient,
	// Set Images instead, or as well, when you know what is in images.
	Entities: func(ctx context.Context, refs []string) (*findings.Answer, error) {
		return lookUp(ctx, refs) // up to 10 at once
	},
}
src.Routes(mux)
```

Put `findings.Capability` in your manifest's `provides`, and `findings.Changed` in `events.provides`.

If your tool can send a webhook when it is done, set `Webhook` to a handler that checks its secret. The tool's id is `r.PathValue("tool")`.

- **Every item names its scans.** One without findings says that nothing was found. When there was no scan, answer the failure `findings.NotScanned`.
- **`Key`** tells a finding from others, and must stay the same from scan to scan. Use the tool's own id for it. Without one, the package makes it from the rule, the software and the place.
- **Never put code or a secret in a text.** Tell the rule, the file and the line.
- **The package checks the rest:** the request, the permissions, and that the answer fits the contract. It keeps the 5,000 worst findings.

[Security problems](../../../kigumi/docs/plugins/providing.md#security-problems) says more about a good answer.

## `scanfile`

Reads the file a security scanner wrote:

```go
file, err := scanfile.Read(body) // or scanfile.ReadFrom(r)
switch {
case errors.Is(err, scanfile.ErrTooLarge): // over 32 MiB, unpacked
case errors.Is(err, scanfile.ErrNoScan): // an SBOM, without results
case errors.Is(err, scanfile.ErrNoTool): // it doesn't name its tool
case errors.Is(err, scanfile.ErrFormat): // not a file it reads
}
for _, scan := range file.Scans { // one for each tool
	use(scan.Tool, scan.Kinds, scan.Findings)
}
```

It takes CycloneDX 1.4 to 1.7 with vulnerabilities, and SARIF 2.1.0, as JSON. They can also be gzipped or in an attestation.

- **CycloneDX is better for images.** SARIF has no field for a package, so the reader looks for it in the text of Trivy and Grype.
- **Code and secrets stay out.** The reader never takes the lines that a file quotes.
- **`Kinds` can be empty.** A SARIF file without results doesn't tell what its tool looked for. Ask the sender, and don't take it for safe.
- **`LeftOut`** counts results that aren't about security, such as a linter's.
- **`file.Subjects`** has the digests of the image it is about, when the file tells. Compare them with your image's.

## `imageref`

Reads an image's name as container tools do. `nginx` is then `docker.io/library/nginx`:

```go
ref, err := imageref.Parse("nginx:1.28")
ref.Tagged() // docker.io/library/nginx:1.28
ref.Pinned() // host/path@digest, or "" without a digest
```

## `running`

Finds which images a Component, Instance or Resource runs, from the plugins that know deployments (`deployment-source.v1`). For what was never deployed, it finds the newest image in its registry:

```go
finder := &running.Finder{Core: s.core, Plugin: "The security plugin"}

var what running.Map // what the catalog has that can run something
err := what.List(ctx, catalogClient, time.Now())

tools, err := finder.Providers(ctx, running.Deployments)
target := what.Targets["component:default/web"]
found, err := finder.Look(ctx, tools, target, what.Images(target), before)
for _, u := range found.Uses {
	use(u.Pinned()) // by its digest, "" when that isn't known
}
for _, r := range found.Runs {
	use(r.Version) // as the deploy tool names it
}
```

- **`found.How`** is `running.Deployed`, `running.Newest`, or `""` when no image is known. `found.Message` then says why.
- **An error** means that a plugin is away. Keep what you knew, and try again after `running.Backoff`.
- **`before`** is what `Look` found the last time. It is used again when nothing changed, so the registry is asked less.
- **`running.Hints`** collects what events told of until you get to it. When there is too much, it says to look at everything.
- **`what.Owners(ref)`** tells which services a file in a Repository belongs to.

The plugin asks as itself, so it needs `deployment-source.history.read`, `registry.tag.read` and `registry.image.read`.

## `toolprojects`

Connects entities to projects in a tool such as SonarQube, and keeps what the tool knows of them. [sonarqube](../../sonarqube/README.md) and [dependencytrack](../../dependencytrack/README.md) are made with it:

```go
projects := toolprojects.New(toolprojects.Options[report]{
	Plugin:  name,
	Tool:    toolprojects.Tool{Name: "SonarQube", Key: "key", Project: keyRE, Limit: limitRE, Invalid: "This is no project key."},
	Catalog: catalogClient,
	Health:  &health,
	Metrics: registry,
	Hook:    toolprojects.Hook{Signature: "X-Signature", Project: projectOf},
	Events:  func(refs []string) []events.Event { return facts.ChangedEvents(refs) },
})
projects.Connect(core, token)
projects.Configure(toolprojects.Config[report]{Servers: servers, Rules: rules, SecretsDir: dir, Read: read})
go projects.Run(ctx)

found, err := projects.Resolve(ctx, "component:default/web")
if found.Target != nil {
	state := projects.Look(found.Target) // never waits for the tool
	use(state.Data)                      // what Read answered, nil until then
}
```

- **You write `Read`.** It reads one project of one server. It runs in the background, again after each webhook, and when an entity gets another project.
- **The rules are in your config.** `ParseRules` checks them, `ServerConfig.Check` the servers, and `Schema` gives the config's schema. Each rule has limits, so no team can show another team's project.
- **`Target.NotFound()`** is the message for a project that isn't there, and for one outside the limits. They are the same on purpose.
- **`Instances`** gives an Instance the project of its Component. **`ByEntity`** is for a tool where the result depends on the entity, such as on the version it runs.
- **`projects.Webhook`** is the handler for `findings.Source`. It checks the signature or token, and audits what it refuses.

Put `toolprojects.Event(name, tool)` in `events.publishes` of your manifest, and `toolprojects.Changed(name)` in `subscribes`, so that replicas hear of each other's webhooks. It also gives the metrics and health conditions that [sonarqube's README](../../sonarqube/README.md#is-it-working) lists.

## `download`

Reads a public list from an `https` address, only when it changed:

```go
etag, changed, err := download.Read(ctx, download.From{Address: url, ETag: last}, func(r io.Reader) error {
	return parse(r) // set a limit of your own
})
var later *download.Later
if errors.As(err, &later) {
	wait(later.Wait) // the server asked to be left alone for so long
}
```

A request tells nothing about who asks. `CAFile` adds certificate authorities, such as those of a mirror. The usual proxy variables work.

## `workflowfields`

For workflow engines. It checks what a person gave a Workflow's entity fields, as `workflow.v1` says every engine must:

```go
fields, err := workflowfields.Parse(workflow.Spec) // spec.fields; an error is the Workflow's
cx := workflowfields.Context{Workflow: workflowJSON, Target: targetJSON} // Target: nil for no entity
got, problems, err := workflowfields.Resolve(ctx, fields, values, catalogClient, authzClient, userToken, cx)
```

- **`problems`** says what is wrong with each field. Answer `invalid_values`.
- **`err`** means the catalog or the permission plugin couldn't answer. Refuse the run.
- **`got.Values`** are the full refs to send to the engine.
- **`got.Refs`** and **`got.Context`** go in the run's permission check, as `context.entities` and `context.fields`.

**Resolve again for each retry or rerun,** from the values the run kept. A policy then sees the same entities each time.

A ref without a kind takes the field's first kind. One without a namespace takes `default`.

For [picker fields](../../guides/workflow-fields.md#workflow-picker-fields), use `ParsePickers` and `ResolvePickers` the same way.

### Fields with `where`

`field.Selector(target, values, entities)` gives the selector for one run. The picker and `Resolve` both use it, so they agree.

- **`waitingOn`** names what is missing: another field, or `workflowfields.Target` for the run's entity.
- **`ReadEntities`** reads the entities that `{entities.X...}` needs.
- **`Order`** gives the order to resolve fields in. It and `Parse` refuse fields that depend on each other in a circle.
- **`Find`** asks the catalog whether the selector takes one entity.

### Fields with `requires`

`Resolve` checks the permission on every value, as the user, all in one call. `Field.Check` makes the question. Your form's picker should use it too, so the form and the engine ask the same. A denied value gets the problem `workflowfields.Denied`.

## `workflowsecrets`

For a workflow engine. It finds where the secrets in a Workflow's `spec.secrets` are kept, with `secrets.v1`. There is never a value.

```go
locations, err := workflowsecrets.Locate(ctx, calls, "workflow:default/deploy", workflow.Spec)
var unusable *workflowsecrets.Unusable
switch {
case errors.As(err, &unusable): // 422 secrets_unusable: err says which secret, and why
case err != nil:                // 503 secrets_unavailable: workflowsecrets.Unavailable(err)
}
params[workflowsecrets.Param] = locations.Param() // KIGUMI_SECRETS
```

- **Check first that the person may start the run.** `Locate` asks as your plugin, since it is the Workflow's owner who has to be able to use the secrets.
- **Don't start the run on an error.** It needs its secrets.
- **Don't show the param on the run's page.** Where secrets are takes a permission of its own.

## `workflowruns`

For workflow engines. Every engine then checks an action with the same permission and context, so one policy covers them all:

```go
perm, ok := workflowruns.Permission(workflowruns.ActionRetry) // workflow.run.start
var ents workflowruns.Entities                                // each once, in order
ents.Add(targetRef)
for _, ref := range got.Refs { // from workflowfields.Resolve
	ents.Add(ref)
}
cx := workflowruns.Context(labels, targetRef, &ents, got.Context) // labels: "key=value"
```

`context.labels` is always there. `target`, `entities` and `fields` are there when the run has any.

Cut a log into pages:

```go
page := workflowruns.Page(workflowruns.Lines(content), nil) // the last lines; or from &offset, the first line being 0
```

A page has at most 1,000 lines (`MaxLogLines`), each cut at 16 KiB (`MaxLineBytes`).

Count the runs, for `workflow_*` among [the SDK's metrics](../README.md#the-sdks-metrics):

- **`RunStarted(trigger)`:** once for each run the engine starts. `Triggers` has the values.
- **`RunFinished(status, skipped, took)`:** once when it finishes.
- **`SetActive(statuses)`:** how many runs are not finished, each time the engine looks.

When a run changes, publish `workflowruns.RunChanged` with a `RunChangedData`. It is `workflow.v1`'s own event type, so name it in the manifest's `events.provides`.

## `notifychannel`

Count each delivery of a `notify-channel.v1` channel once, by how it ended:

```go
start := time.Now()
err := send(r.Context(), msg)
result := notifychannel.Sent
if err != nil {
	result = notifychannel.Retry // or Rejected, or RateLimited
}
notifychannel.SendingContext(r.Context(), start, result)
```

When a delivery ends without sending, use `Delivered`:

```go
notifychannel.Delivered(notifychannel.Duplicate) // or RateLimited, or Retry when it is being sent already
```

### Send each delivery once

A retry can come after the first try was sent, when its answer was lost. `notifychannel/sent` remembers what was sent for a week, in your [store](running.md#store):

```go
var migrations = store.Join(own, sent.Migrations)

at, busy, err := log.Begin(ctx, d.ID, time.Now()) // log := sent.New(db)
switch {
case err != nil, busy: // answer 503 with Retry-After
case !at.IsZero():     // it was sent before: answer 202
}
```

After sending, call `Add`. If you didn't send it, call `Failed`, so that it can be tried again at once.

You then have `notify_channel_*` among [the SDK's metrics](../README.md#the-sdks-metrics), the same for every channel.

## `auditsink`

Write a plugin that keeps a copy of core's audit log somewhere, such as in a SIEM. You write the config and a `Keeper`:

```go
var plugin = auditsink.Plugin{Name: "audit-sink-x", Version: buildinfo.Version(), Title: "Audit to X",
	ConfigSchema: configSchema, Configure: configure}

func main() {
	os.Exit(auditsink.Main(plugin, os.Args[1:], envfile.Getenv(os.Getenv), os.Stdout, os.Stderr))
}

func configure(raw []byte) (auditsink.Keeper, error) { // Keep, Check, Close
	return newKeeper(raw)
}
```

`Main` does the rest: flags, manifest, config, health and the events from core.

- **`Keep`** gets checked batches, from core only: one core instance, in order, with no gap. Return `nil` only once the batch is kept. Core sends it again after an error, so expect the same event twice.
- **`Check`** runs every minute, and after a batch fails. It sets the condition `SinkReachable`. The plugin stays ready when that is `False`, so that core goes on sending and the sink catches up.
- **`Configure`** must not reach the place itself. That is `Check`'s work.
- **Error texts** are shown to admins. Keep secrets out.

[`audit-sink-http`](../../audit-sink-http/main.go) is a small one.

## `editurl`

For sources. An admin writes where to edit a file, and you fill it in:

```go
p, err := editurl.Parse(cfg.EditURL, "branch", "line") // {path}, and the placeholders you can fill
if err != nil {
	return fmt.Errorf("invalid editUrl: %w", err)
}
doc.EditURL = p.Expand("catalog/teams/org.yaml", map[string]string{"branch": "main", "line": "12"})
```

A pattern is an `http` or `https` URL without a user name or password. It contains `{path}`, and all placeholders come after the host. Values keep their slashes. Everything else is escaped, so they are safe in a path and in a query.

## `pager`

Draw the shell's pager on a page you make on the server:

```go
page, size := pager.Parse(r.URL.Query(), 50)
matches := filter(all) // the whole list, filtered
p := pager.Pager{Page: page, Size: size, DefaultSize: 50, Total: len(matches),
	Path: r.URL.Path, Query: r.URL.Query(), Label: "Pages of entities"}
rows := matches[min((page-1)*size, len(matches)):min(page*size, len(matches))]
p.Count = len(rows)
// in the template: {{.Pager.HTML}}
```

It looks like the one [`pager.js`](../../ui-shell/docs/plugin-pages.md) draws. Pages are links, so people can bookmark them and read them without JavaScript. Links keep the query's filters, and set `page` and `limit`.

## `timezone`

```go
timezone.Format(t, timezone.Org())                // "Jan 19, 2027, 09:00 CET": kigumi.yml's zone
loc := timezone.Load(profileZone, timezone.Org()) // a person's or group's zone, else kigumi.yml's
timezone.FormatDate(t, loc)                       // "Jan 19, 2027": the date where the reader is
```

- **Text for everyone,** such as a status message, uses `timezone.Org()`. That is `timezone` in kigumi.yml, which core passes as `KIGUMI_TIMEZONE`, or UTC.
- **Notifications** don't format times. Send them as `timestamps`, and name them in the text: `{expires}` or `{expires|date}`. The hub writes each in its reader's zone, with `Fill`.
- **API fields, events and logs** stay in UTC and never use this package.

The zone is always written. Zones are IANA names, so summer time is right. The package has the zone data in it, for hosts without it.
