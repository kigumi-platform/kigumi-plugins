# software-source-upload

Takes SBOMs from your CI, or uploaded by hand, and tells other plugins what is in them. An SBOM is a list of the software something contains, with versions. [end-of-life](../end-of-life/README.md) uses it to tell what is out of support.

Most services don't need this plugin. When your images have their SBOM in the registry, the [registry plugin](../registry/docs/software.md) reads it there. Use this one for the rest:

- **A service without an image,** such as a virtual machine, a serverless function or a mobile app.
- **An image without an SBOM in its registry,** when you can't attach one there.

New to SBOMs? Start with the guide [Turn on SBOMs](../guides/sboms.md).

## Quick start

1. **Add the plugin:**

    ```yaml
    plugins:
      - name: software-source-upload
        run: ./software-source-upload/bin/software-source-upload
        requires: [catalog.v1, permission.v1]
    ```

2. **Let your CI send SBOMs.** Give its service account `software-source-upload.sbom.create` on its services. [`examples/policy.yaml`](examples/policy.yaml) has this, and what the plugins need.

3. **Make an SBOM and send it:**

    ```sh
    syft scan dir:. --output spdx-json=sbom.json
    curl --fail-with-body -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
      --data-binary @sbom.json "https://kigumi.example.com/api/software-source-upload/sboms?entity=component:default/receipts"
    ```

The service's **End of life** card has it within seconds. [`examples/github-actions.yaml`](examples/github-actions.yaml) is a whole CI job, which needs no stored secret. [`examples/scan-images.yaml`](examples/scan-images.yaml) scans images others build.

## Send an SBOM

`POST /api/software-source-upload/sboms`, with the SBOM as the body. Say what it is of:

| Parameter | What it is |
|---|---|
| `entity` | An entity, such as `component:default/receipts`. When its environments run different versions, send one for each Instance, such as `instance:default/receipts-prod`. |
| `image` | An image with its digest, such as `ghcr.io/acme/receipts@sha256:...`. A tag isn't taken, since it can move to another image. |

It takes SPDX 2.2 and 2.3, and CycloneDX 1.4 to 1.7, as JSON. An attestation with one of them works too. Gzip makes it about ten times smaller to send.

A new SBOM takes the place of the one before. An entity's counts for [`renewDays`](#configuration), so send it with each release, or on a schedule. After that, its software is not known. An image never changes, so its SBOM doesn't expire.

`DELETE` with the same parameter removes what was sent.

| Answer | What to do |
|---|---|
| `403 forbidden` | Give the sender [the permission](#who-can-send). |
| `404 not_found` | Check the entity's name, and that the sender can read it. |
| `413 too_large` | The SBOM is over 32 MiB unpacked. Leave out single files, which most scanners can do. |
| `422 unreadable`, `empty` | Check the format, and that the scanner found something. |
| `422 wrong_image` | The attestation is about another digest. |
| `429`, `503` | Try again after the seconds in `Retry-After`. |

## Upload one by hand

Use this for software you buy, or a service whose CI can't send one. In the catalog, open the entity's **⋮** menu and choose **Upload SBOM**. It takes the same files as the API, one at a time.

The dialog also shows who sent the SBOM that is there, and until when it is valid. **Remove** takes it away.

The item is there for people who have [the permission](#who-can-send). An upload has the same checks, limits and audit events as one from CI.

`GET` on the same address answers what the dialog shows, for an entity.

## Who can send

| Permission | On | Give it to |
|---|---|---|
| `software-source-upload.sbom.create` | An entity, or the `Repository` of an image | A team's CI, and people who upload by hand, for what the team owns |
| `software-source-upload.image.create` | | One job that scans every image, never a team |

When several Repositories in the catalog have the same image, the sender needs the permission on all of them. So a team can't get a say in another's image by listing it as its own.

With no permission plugin installed, nobody can send.

A service account also needs `plugin.access` on this plugin and `catalog.entity.read` on the entity, as in the [example](examples/policy.yaml). If its token has scopes, it needs `software-source-upload:write`.

The plugin itself needs `catalog.entity.read` on Repositories and Groups.

## How far to trust it

An SBOM is what the sender claims. The plugin can't prove that it is true or complete, so it makes clear where it is from and limits what it can do:

- **The registry comes first.** For an image, end-of-life uses a sent SBOM only when no registry has one.
- **The sender is shown** with the software on the entity's page.
- **Every upload is [audited](#audit-events),** also a refused one, with the sender and the file's SHA-256.
- **Nothing in it is run, opened or fetched.** Only names, versions, package URLs and paths are kept, and pages show them as plain text.
- **Limits come first.** Who sends, what for and how often is checked before the file is read. Then its size, unpacked size and depth are limited, and 4 are read at a time.

Attach SBOMs to images in the registry when you can. They then stay with the image, and other tools can use them too.

## What is kept

The file itself isn't kept. The plugin keeps the list of software in its [database](../../kigumi/docs/configuration/database.md), compressed. Its size there has limits:

- Only the newest list for each entity and image.
- The 100 images of one name that were asked about last.
- An image nobody asks about for 90 days is forgotten. An entity's list goes 90 days after it stopped counting.
- All lists together stay under `maxKeptBytes`, and one entity or image name under a quarter of it. When it is full, new ones are refused and the metric counts them. Nothing that counts is dropped to make room.

If you lose the database, send the SBOMs again. Look after it with `software-source-upload db`.

## Configuration

| Key | Default | Description |
|---|---|---|
| `uploadsPerMinute` | `60` | Requests a minute from each sender, up to 10,000. Raise it for a job that scans every image. |
| `maxKeptBytes` | `268435456` | How many bytes all lists may take, 256 MiB by default. From 16 MiB to 16 GiB. |
| `renewDays` | `90` | For how many days an entity's SBOM counts, up to 730. |

## Metrics

The plugin serves its metrics to core, which adds them to `/_kigumi/metrics` with `plugin="software-source-upload"`. It also serves [the SDK's](../sdk/README.md#the-sdks-metrics).

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `software_source_upload_uploads_total` | counter | `result` (`kept`, `forbidden`, `not_found`, `invalid`, `too_large`, `wrong_image`, `rate_limited`, `full`, `unavailable`) | SBOMs sent. Raise `maxKeptBytes` when some are `full` |
| `software_source_upload_kept` | gauge | `of` (`image`, `entity`) | Lists kept, counted each hour |
| `software_source_upload_kept_bytes` | gauge | | How many bytes they take, of `maxKeptBytes` |

## Audit events

| Type | When | Data |
|---|---|---|
| `software-source-upload.sbom.create` | An SBOM was sent, or refused | `subject`, `sha256`, `bytes`, `parts` |
| `software-source-upload.sbom.delete` | One was removed, or that was refused | `subject` |

`subject` is the entity or the image. `sha256` is of the file as it was sent, so you can tell which file from CI it was.

## Development

```sh
make build   # bin/software-source-upload and bin/plugin.yml
make test
go test -fuzz FuzzSend   # broken and hostile SBOMs, until you stop it
```
