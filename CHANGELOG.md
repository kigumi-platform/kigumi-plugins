# Changelog

What changed in each version of the plugins, the Go SDK and the examples. kigumi core has the same versions and [a changelog of its own](../kigumi/CHANGELOG.md). The website has [both changelogs on one page](https://kigumi.sadman.xyz/docs/changelog/).

**Before you upgrade,** read "Action needed" in every version after yours, in both. Until v0.1.0, any version can change config and contracts.

## v0.1.0-alpha.4 - 2026-12-28

### Added

- **Demo:** `make dev` runs the demo with `kigumi dev`.
- **Load test:** `make load` makes up a company of any size, has people use kigumi, and tells you which goals it met. See [its guide](examples/load/README.md).
- **ui-shell:** pages reload when a plugin you are changing comes back, and show what didn't build. This is only on with `kigumi dev`.

### Changed

- **catalog:** lists, search and filters are much faster with many entities and people. It keeps what each person can see, and drops it with the next request after a rule changes.

### Fixed

- **catalog:** a validator that was still starting is asked again after 5 seconds. Its problems could be missing until the next change of the catalog.
- **permission-rbac:** it reads the declared permissions again after a second when the first read fails. For up to 30 seconds, a permission didn't grant what it implies.
- **workflows:** no more warnings about event plugins that aren't installed.

## v0.1.0-alpha.3 - 2026-12-28

### Changed

- **Examples:** Compose, high availability and Kubernetes start from the published images, so you no longer have to build every plugin.
- **Images:** they also get the tag `latest`: the newest version, or the newest pre-release while there is nothing else.

### Fixed

- **Examples:** the Compose files have health checks of their own. Podman loses those of an image it pulls, so containers never showed as healthy.

## v0.1.0-alpha.2 - 2026-12-28

The first version with images: one for each plugin, and a bundle with core and every plugin.

### Fixed

- **Go SDK:** its tests find core's dashboards when the SDK comes from Go's module cache. This stopped the release of v0.1.0-alpha.1.

## v0.1.0-alpha.1 - 2026-12-28

The first public release, as Go modules only. Its images weren't published: use v0.1.0-alpha.2 or later.

### Added

- **Audit:** `audit`, with copies to S3, syslog and HTTP.
- **Docs:** `docs`, with pages from git or folders, search and diagrams. TechDocs sites work as they are.
- **Go SDK:** it does the common work of a plugin, for the ones you write.
- **Notifications and calendar:** `notifications`, `notify-email`, `notify-webhook` and `calendar`.
- **Repositories, registries and events:** `scm`, `registry` and `event-intake` start workflows from what happens in your tools.
- **Secrets:** `secrets` with `secret-store-vault` for Vault and OpenBao. They never show values.
- **Sign-in and access:** `auth-oidc`, `auth-basic`, `auth-guest`, `auth-token` for API tokens and service accounts, and `permission-rbac` for roles and policies.
- **Software catalog:** `catalog`, with sources for git, folders, calendars and the people who sign in. `catalog-defaults` and `catalog-validation` keep entities complete and correct. Backstage's `catalog-info.yaml` files work as they are.
- **User interface:** `ui-shell`, `picker-static`, and API docs for your services and for kigumi.
- **Workflows and deployments:** `workflows` with `workflow-dagu`, and `deployments` with `deployment-source-workflows`.
