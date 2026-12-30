# Turn on SBOMs

An SBOM is a list of the software inside something, with versions. A scanner or your build makes it. With SBOMs, kigumi can tell which services run software that is [out of support](end-of-life.md).

Nobody types versions into the catalog. Pick the way that fits what you run:

| What runs | Where its list comes from |
|---|---|
| An image your team builds | [Its build](#images-your-teams-build), kept in the registry |
| An image from someone else | [The registry's scanner, or a job](#images-from-others) |
| A database or cluster | [Its metrics](../software-source-prometheus/README.md), no SBOM needed |
| Anything without an image | [Its CI sends it](#services-without-an-image) |

Start with the images your teams build. It is one line in each build, and often covers most services.

## Images your teams build

With Docker Buildx, add `--sbom=true`:

```sh
docker buildx build --sbom=true --push -t ghcr.io/acme/receipts:1.4.2 .
```

In GitHub Actions, with `docker/build-push-action`:

```yaml
- uses: docker/build-push-action@v6
  with:
    push: true
    sbom: true
    tags: ghcr.io/acme/receipts:${{ github.sha }}
```

If your teams share a build template, change it there once.

Do you build with another tool, such as Kaniko, Buildah or ko? Scan the image after the push, and attach the list to it with [cosign](https://docs.sigstore.dev/):

```sh
IMAGE=ghcr.io/acme/receipts@sha256:...
syft scan "$IMAGE" --output spdx-json=sbom.json
cosign attest --yes --type spdxjson --predicate sbom.json "$IMAGE"
```

The [registry plugin](../registry/docs/software.md) finds the list in each of these places. It needs read access to your registry.

## Images from others

Many official images on Docker Hub have an SBOM already. For the rest, choose one:

- **Your registry makes them.** Harbor 2.11 and later does so for each push, once you turn on **SBOM generation** in the project.
- **You mirror the images** into your own registry. Then scan and attest them there, as above.
- **One job sends them.** When you can't write to the registry, a job scans the images and sends the lists to [software-source-upload](../software-source-upload/README.md). It needs the permission `software-source-upload.image.create`, so run it from a repository only the platform's owners can change. [An example job](../software-source-upload/examples/scan-images.yaml) does it each night.

## Services without an image

For a virtual machine, a function or a mobile app, scan the source or the build's output in CI. Then send the list to [software-source-upload](../software-source-upload/README.md):

```sh
syft scan dir:. --output spdx-json=sbom.json
curl --fail-with-body -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  --data-binary @sbom.json "https://kigumi.example.com/api/software-source-upload/sboms?entity=component:default/receipts"
```

The job needs no stored secret: it [exchanges its own token](../auth-token/docs/ci-tokens.md) for one that lasts an hour. [A whole job](../software-source-upload/examples/github-actions.yaml) is ready to use.

Send the list again with each release. After 90 days without a new one, the service's software counts as not known.

## Software you buy

A vendor can give you an SBOM as a file. Upload it once for each version you install:

1. Open the software's page in the catalog.
2. In the **⋮** menu, choose **Upload SBOM**, and pick the file. It is SPDX or CycloneDX in JSON, gzipped or not.

You see the item when you have the permission `software-source-upload.sbom.create` on the entity.

It counts for 90 days, like any other. Ask the vendor for a new one with each update.

## Check that it works

1. Open the service's page. Its **End of life** card has the software with support dates. **See all software** has the images, and where each list is from.
2. Open **End of life**, then the tab **Not known**. It has what is still without a list, and why.
3. If an image has a list but something is missing from it, look in the SBOM itself. Scanners differ. Some list only operating system packages.

## Before you rely on it

- **A list is as good as its scanner.** Software compiled into a program can be missing. Try your scanner on an image you know well.
- **Whoever can push an image can attach a list to it.** So limit who can push. The same goes for who can send one.
- **A full list helps an attacker.** People see what has a support date. Everything else takes a [permission of its own](../end-of-life/README.md#what-it-may-read).
