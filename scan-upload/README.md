# scan-upload

Takes the results of your security scanners and SBOMs, from CI or by hand, and tells other plugins what is in them.

- **A scan** lists problems: known vulnerabilities, weak code, secrets and unsafe settings.
- **An SBOM** lists the software inside something, with versions. [end-of-life](../end-of-life/README.md) uses it to tell what is out of support.

kigumi doesn't scan anything itself. Keep the scanners you have, and add one step that sends their result.

New to SBOMs? Most services don't need to send one: when your images have theirs in the registry, the [registry plugin](../registry/docs/software.md) reads it there. The guide [Turn on SBOMs](../guides/sboms.md) helps you choose. For vulnerabilities, [Scan your images](../guides/scan-images.md) goes step by step.

## Quick start

1. **Add the plugin:**

    ```yaml
    plugins:
      - name: scan-upload
        run: ./scan-upload/bin/scan-upload
        requires: [catalog.v1, permission.v1]
    ```

2. **Let your CI send.** Give its service account `scan-upload.scan.create` and `scan-upload.sbom.create` on its services and repositories. [`examples/policy.yaml`](examples/policy.yaml) has this, and what the plugins need.

3. **Scan an image and send the result:**

    ```sh
    IMAGE=ghcr.io/acme/receipts@sha256:...
    trivy image --format cyclonedx --scanners vuln --output scan.json "$IMAGE"
    curl --fail-with-body -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
      --data-binary @scan.json "https://kigumi.example.com/api/scan-upload/scans?image=$IMAGE&sbom=true"
    ```

With `sbom=true`, the same file also tells which software the image has.

These examples are whole CI jobs, and need no stored secret:

| Example | What it does |
|---|---|
| [`scan-images.yaml`](examples/scan-images.yaml) | Scans every image that runs, each night. [security](../security/README.md#scan-what-runs) tells which |
| [`gitlab-ci.yml`](examples/gitlab-ci.yml) | Scans the image a GitLab pipeline built |
| [`scan-code.yaml`](examples/scan-code.yaml) | Scans a repository's code with Semgrep and Gitleaks |
| [`github-actions.yaml`](examples/github-actions.yaml) | Sends the SBOM of a service without an image |

## Send a scan

`POST /api/scan-upload/scans`, with the scanner's file as the body.

### Choose the format

| You scan | With, such as | Send |
|---|---|---|
| Images and installed software | Trivy, Grype | **CycloneDX** 1.4 to 1.7 |
| Code, secrets and settings | Semgrep, gosec, Gitleaks, Trivy | **SARIF** 2.1.0 |

Both are JSON. Gzip makes them about ten times smaller to send, and an attestation with one of them works too.

SARIF works for images as well, but it has no field for the package a vulnerability is in. CycloneDX tells more.

### Say what you scanned

Give one of these:

| Parameter | What it is |
|---|---|
| `image` | An image with its digest, such as `ghcr.io/acme/receipts@sha256:...`. A tag isn't taken, since it can move to another image. |
| `repository` | The code of a git `Repository`, such as `repository:default/receipts`. |
| `entity` | Anything else in the catalog, such as `component:default/receipts` for a service without an image. |

And these when you need them:

| Parameter | When |
|---|---|
| `sbom=true` | The file lists all the software, not only what is unsafe. It is then kept as the SBOM too. For CycloneDX. |
| `branch` | You scan several branches. One that isn't the Repository's `spec.defaultBranch` is refused, so that work in progress doesn't count. |
| `path` | You scanned only one folder of a repository, such as `services/receipts`. |
| `category` | You send two scans of the same tool, such as `api` and `web`. |
| `kinds` | The tool can look for several things, and found none. See [below](#when-nothing-is-found). |

### What it replaces

A new scan takes the place of the last one by the same tool, for the same image, repository or entity. Scans of other tools stay beside it, up to 20.

Does one tool send two files of the same thing? Give each a `category`, or the second takes the place of the first.

A scan counts for [`scanDays`](#configuration), also for an image. The image doesn't change, but new problems are found in it. After that, it counts as not scanned. So scan on a schedule, not only in builds.

### When nothing is found

A scan without results is good news, and is kept as that. Send it too.

Some tools look for several things, and SARIF doesn't tell which. For those, add `kinds`, with what you turned on:

```text
/api/scan-upload/scans?repository=repository:default/receipts&kinds=secret,configuration
```

The kinds are `vulnerability`, `code`, `secret` and `configuration`. The plugin asks for them with `422 kinds_unknown` when it can't tell.

## Send an SBOM

`POST /api/scan-upload/sboms`, with the SBOM as the body and an `image` or `entity`. Use it for what has no SBOM in a registry:

- **A service without an image,** such as a virtual machine, a serverless function or a mobile app.
- **An image without an SBOM in its registry,** when you can't attach one there.

```sh
syft scan dir:. --output spdx-json=sbom.json
curl --fail-with-body -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  --data-binary @sbom.json "https://kigumi.example.com/api/scan-upload/sboms?entity=component:default/receipts"
```

It takes SPDX 2.2 and 2.3, and CycloneDX 1.4 to 1.7, as JSON, gzipped or not, or in an attestation. When a service's environments run different versions, send one for each Instance, such as `instance:default/receipts-prod`.

A new SBOM takes the place of the one before. An entity's counts for [`renewDays`](#configuration), so send it with each release, or on a schedule. An image never changes, so its SBOM doesn't expire.

## Answers

`201` tells what was kept. `notes` has what was left out, and what you could send better. `DELETE` with the same parameters removes what was sent; for scans, `tool` names one of them.

| Answer | What to do |
|---|---|
| `403 forbidden` | Give the sender [the permission](#who-can-send). |
| `404 not_found` | Check the entity's name, and that the sender can read it. |
| `413 too_large` | The file is over 32 MiB unpacked. Leave out single files, which most scanners can do. |
| `422 unreadable`, `empty`, `no_tool` | Check the format, and that the scanner finished. |
| `422 no_scan` | It is an SBOM without scan results. Send it to `/sboms`. |
| `422 kinds_unknown` | Add [`kinds`](#when-nothing-is-found). |
| `422 wrong_image` | The file is about another digest, which the message names. |
| `422 other_branch`, `not_code` | Send only scans of a git Repository's default branch. |
| `422 too_many_scans` | Remove old ones, or use fewer categories. |
| `429`, `503` | Try again after the seconds in `Retry-After`. |

## Upload one by hand

Use this for software you buy, or a service whose CI can't send. In the catalog, open the entity's **⋮** menu and choose **Upload scan results**. It takes the same files as the API, one at a time, and sees which of the two each is.

The dialog also shows what is there, who sent it and until when it is valid. **Remove** takes it away.

The item is there for people who have [the permission](#who-can-send). An upload has the same checks, limits and audit events as one from CI.

`GET` on the same addresses answers what the dialog shows, for an entity.

## Who can send

| Permission | On | Give it to |
|---|---|---|
| `scan-upload.scan.create` | An entity, or the `Repository` of the code or image | A team's CI, and people who upload by hand, for what the team owns |
| `scan-upload.sbom.create` | The same | The same |
| `scan-upload.image.create` | | One job that scans every image, never a team |

When several Repositories in the catalog have the same image, the sender needs the permission on all of them. So a team can't get a say in another's image by listing it as its own.

With no permission plugin installed, nobody can send.

A service account also needs `plugin.access` on this plugin and `catalog.entity.read` on the entity, as in the [example](examples/policy.yaml). If its token has scopes, it needs `scan-upload:write`.

The plugin itself needs `catalog.entity.read` on Repositories and Groups.

Reading what was found is a permission of its own, [`security-source.finding.read`](../../kigumi/spec/capabilities/security-source.v1/openapi.yml).

## How far to trust it

A file is what the sender claims. The plugin can't prove that it is true or complete, so it makes clear where it is from and limits what it can do:

- **The registry comes first.** For an image, end-of-life uses a sent SBOM only when no registry has one.
- **No tool hides what another found.** An empty scan takes the place only of the same tool's.
- **Every upload is [audited](#audit-events),** also a refused one, with the sender and the file's SHA-256. For a scan, the event has how many problems it has, and how many the one before had.
- **Nothing in it is run, opened or fetched.** Pages show names and texts as plain text.
- **Limits come first.** Who sends, what for and how often is checked before the file is read. Then its size, unpacked size and depth are limited, and 4 are read at a time.

## What is kept

The file itself isn't kept. **Secrets and code never are:** many scanners quote the line they found, with the password in it. The plugin leaves out these lines while it reads the file, and keeps the rule, the file and the line number.

The rest is in its [database](../../kigumi/docs/configuration/database.md), compressed, with limits:

- The newest SBOM of each entity and image, and the newest scan of each tool.
- The 5,000 worst problems of each scan.
- The 100 images of one name that were asked about last.
- An image nobody asks about for 90 days is forgotten. What is kept of an entity goes 90 days after it stopped counting.
- All of it stays under `maxKeptBytes`, and one entity or image name under a quarter of it. When it is full, new files are refused and the metric counts them. Nothing that counts is dropped to make room.

If you lose the database, send the files again. Look after it with `scan-upload db`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `uploadsPerMinute` | `60` | Requests a minute from each sender, up to 10,000. Raise it for a job that scans every image. |
| `maxKeptBytes` | `268435456` | How many bytes all SBOMs and scans may take, 256 MiB by default. From 16 MiB to 16 GiB. |
| `renewDays` | `90` | For how many days an entity's SBOM counts, up to 730. |
| `scanDays` | `30` | For how many days a scan counts, up to 730. |

## Metrics

The plugin serves its metrics to core, which adds them to `/_kigumi/metrics` with `plugin="scan-upload"`. It also serves [the SDK's](../sdk/README.md#the-sdks-metrics).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `scan_upload_uploads_total` | counter | `type` (`sbom`, `scan`), `result` (`kept`, `forbidden`, `not_found`, `invalid`, `too_large`, `wrong_image`, `rate_limited`, `full`, `unavailable`) | Files sent. Raise `maxKeptBytes` when some are `full` |
| `scan_upload_kept` | gauge | `type`, `of` (`image`, `entity`) | SBOMs and scans kept, counted each hour |
| `scan_upload_kept_bytes` | gauge | | How many bytes they take, of `maxKeptBytes` |

## Audit events

| Type | When | Data |
|---|---|---|
| `scan-upload.sbom.create` | An SBOM was sent, or refused | `subject`, `sha256`, `bytes`, `parts` |
| `scan-upload.sbom.delete` | One was removed, or that was refused | `subject` |
| `scan-upload.scan.create` | A scan was sent, or refused | `subject`, `sha256`, `bytes`, `tools`, `findings`, `before` |
| `scan-upload.scan.delete` | Scans were removed, or that was refused | `subject`, `tools` |

`subject` is the entity or the image. `sha256` is of the file as it was sent, so you can tell which file from CI it was. A scan with `findings` 0 and a `before` over 0 is worth a look: either the problems were fixed, or somebody sent an empty file.

## Development

```sh
make build   # bin/scan-upload and bin/plugin.yml
make test
go test -fuzz FuzzSend   # broken and hostile files, until you stop it
```
