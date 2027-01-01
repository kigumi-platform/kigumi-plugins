# Working on kigumi-plugins

Instructions for anyone starting work in this repository. Read this first; the docs it links are the detail.

## What this is

The first-party plugins of kigumi, a plugin-first internal developer platform. The core lives in the `kigumi` repository, checked out next to this one as `../kigumi`; it runs these plugins, routes traffic to them and proxies calls between them by capability. Each plugin is a separate process that speaks the contracts in `../kigumi/spec`.

## Layout

| Path | What is there |
|---|---|
| `<plugin>/` | One plugin per directory, each its own Go module with a `Makefile`, `README.md` and often `docs/` and `schemas/` |
| `sdk/go` | The Go SDK every plugin uses (listener, health, calls to core, catalog client, events, metrics, logs) |
| `ui-shell/` | The web shell, `kit.css`, icons and the browser APIs plugin pages use |
| `guides/` | Cross-plugin guides (pickers, expressions, backup) |
| `examples/demo/` | The demo: `run.sh`, sample catalog, users and the smoke test |
| `examples/compose/` | kigumi on one host with Compose: the bundle image plus a plugin in its own container |
| `examples/kubernetes/` | Values for core's Helm chart (`../kigumi/charts/kigumi`), a PostgreSQL and test keys |
| `examples/ha/` | Two replicas of everything behind a load balancer, with PostgreSQL, and `failover/`, the test that breaks it |
| `examples/load/` | The load test: a made-up company, the people who use it, and the goals kigumi has to meet |
| `changes/` | Notes for the next version of `CHANGELOG.md`. `changes/README.md` says how to write one |
| `.github/workflows` | CI, and the release a version tag starts. Actions are pinned by commit |
| `.github/actions/go` | Sets up Go in CI, with a cache of its own for each job. Only `main` saves it |
| `tools/` | Scripts for CI: `image-cache.sh` keeps what the image build compiled for the next run |
| `Dockerfile` | Every image: one plugin (`--build-arg PLUGIN`), or the bundle (`--target bundle`). `make images-check` keeps plugins buildable from it |

A plugin that adds a feature has a plain name, such as `catalog` or `workflows`. One that only connects a tool to one contract is named `<capability>-<tool>`, such as `catalog-source-git` or `notify-webhook`, and provides that contract: `TestPluginNames` checks it. A tool with pages of its own, which can feed other plugins too, is one plugin with the tool's name, or the kind's when it works with many products, such as `registry` and `scm`.

The tab and card of a plugin for one tool have the tool's name too, such as SonarQube. A title such as Security is for a feature that many tools feed.

## Commands

```sh
make build     # every plugin, in parallel
make test      # gofmt, go mod tidy and docs checks, then go vet and tests in every plugin and the SDK
make docs-lint # links, and docs that are hard to read
make demo      # every plugin with sample data, http://127.0.0.1:8080
make dev       # the demo with kigumi dev: saving a plugin or the SDK builds and restarts what changed, and open pages reload
make smoke     # the demo driven end to end; must print "smoke: ok" (needs ports 8080, 8090 and 5556 free)
make smoke-postgres   # the same with plugins' records in PostgreSQL, in a container (podman or docker)
make image PLUGIN=catalog   # one plugin's container image (docker buildx, else podman)
make bundle    # core and every plugin in one image; examples/compose and examples/ha run it
make ci        # CI's own jobs, each in a new clone with empty data; run it before a push. JOBS="smoke scan" for some (podman or docker)
make scan      # known vulnerabilities, secrets in the history and insecure code, as CI does; make scan-image IMAGE=<image> for an image
make helm-smoke # core's Helm chart on the running minikube, broken while it is used; must print "helm-smoke: ok" (after make bundle)
make changes-check  # the notes in changes/; with SINCE=<commit>, that every commit after it has one
make release-check  # a release dry run: go install must work on every plugin
make failover  # examples/ha with parts killed while it is used; must print "failover: ok" (after make bundle)
make load      # kigumi under load, against its goals; LOAD_ARGS="-entities 50000" for the largest size. Run nothing else meanwhile
```

- Demo sign-ins: `alice` / `alicepass` (admin), `bob` / `bobpass1` (dev), `carol@example.com` / `carolpass` (dev, single sign-on). Details in `examples/demo/README.md`.
- When a change also touches `../kigumi/spec`, test plugins against it with a `go.work` that uses every plugin module and replaces `kigumi.sadman.xyz/kigumi/spec` with your core checkout's `spec`.
- Plugins keep records with `sdk/go/store`, in SQLite or PostgreSQL, never in files of their own. Tests that use `storetest.Run` cover PostgreSQL only when `KIGUMI_TEST_POSTGRES_URL` names a server (15 or later) they may make schemas in: set it when you change SQL.
- `deployment-source-argocd` is tested against a fake Argo CD. When you change what it asks for, run `TestRealArgoCD` against a real one too (`deployment-source-argocd/docs/setup.md`): Argo CD leaves out fields it doesn't support without an error.
- Judge test results by exit code, not by grepping output.
- Generated docs (such as `ui-shell/docs/plugin-pages.md` icons) are rebuilt with the test's `-update` flag; never hand-edit them. After a change to a manifest's capabilities or a kind's schema, run `go test -run TestPluginDocs -update` in `sdk/go/`: it writes `guides/contracts.md` and the kinds' diagrams. Each plugin's README must document every config option, and every metric it serves: its tests fail otherwise.

## Rules

- **Keep this file current.** Change it in the same commit as the commands, layout or rules it describes; `make test` fails when it names a make target, path or file that no longer exists.

- **Contracts only grow.** Manifests, schemas, capability answers and SDK APIs change additively. No renames, no `v2`.
- **No drift.** When code and docs (or two lists) must agree, there is a test that fails when they don't. Add one when you add such a pair.
- **Keywords are prefixed.** Schema keywords are `x-kigumi-*`; annotations are `kigumi/...`.
- **Secure by default.** Default deny, fail closed, no secrets in logs, events, status or the UI. Secrets are referenced by name, never written in the catalog.
- **UI:** works in light and dark, uses the shell's icons and `kit.css`. Check pages in a real browser.
- **UI text reads like a product.** Short and plain, about what the person can do next: "No deployments yet.", "Couldn't load runs: timeout. Try again.", "You don't have permission to make API tokens. Ask an administrator." Tools don't "say" or "know" things, no hedging ("as far as it knows"), "can" not "may", contractions are fine. This covers page text, badges, status messages, notifications and API errors a page shows. API errors for developers stay exact (`limit is 1 to 200`). `TestUIText` fails on the phrases this rules out.
- **Times for people are in their zone.** Go text: `sdk/go/timezone` (kigumi.yml's zone, zone written) or notify.v1 `timestamps` (each reader's zone); pages: `ui-shell/web/time.js`. API fields, events and logs stay UTC (RFC 3339). `TestTimeText` fails on a time formatted another way.
- **Format:** `gofmt` is enforced by `make test`.
- **Docs are for humans:** follow `../kigumi/docs/STYLE.md`. A new rule goes in the section where its reader looks for it, not on the end of a paragraph. `make docs-lint` fails on text that got harder to read, and on a page that is not in the menu, `mkdocs.yml`.
- **Changes people notice have a note** in `changes/`, in the same commit. When nobody would notice, the commit message has the line `Changelog: none`. CI checks each commit.
- **Say what kigumi supports,** never that it is "compliant" or "certified": auditors certify organisations, not software. A plugin that keeps a data directory has its row in `guides/backup.md`. `make docs-check` holds both.

## Git

- Work in a worktree under `.worktrees/<name>`, never in the main checkout.
- Commit messages: an imperative sentence saying what changes, then a blank line and a body explaining why. Not Conventional Commits. Commits are signed.
- Commits name only the people who made them: no co-author or attribution lines for tools.
- Design plans are discussed, not committed.
- Changes that need a core change land after the core commit.
