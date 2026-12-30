# Software in images

The [registry plugin](../README.md) tells other plugins what an image contains: its operating system, and each package with its version. It reads this from the image's SBOM, a list that a build or a scanner makes and keeps in the registry beside the image.

Nobody types versions. Once your images have SBOMs, their software is known.

## Give your images an SBOM

Any one of these is enough:

| You use | Do this |
|---|---|
| Docker Buildx | Build with `docker buildx build --sbom=true --push`. |
| Harbor 2.11 or later | In the project's **Configuration**, turn on **SBOM generation**. |
| Another scanner, such as Syft or Trivy | Write an SBOM as SPDX or CycloneDX JSON. Attach it with `cosign attest --type spdxjson --predicate sbom.json <image>@<digest>`, or `--type cyclonedx`. |

Many official images on Docker Hub already have one.

> [!TIP]
> Scanners differ in what they find. Some list only operating system packages, and miss software that was compiled into the image. If something is missing from the list, look for it in the SBOM first.

## What the plugin needs

- **The registry in `kigumi.yml`,** with [read access](tags.md#give-the-plugin-read-access). Public images need no credential. The plugin says nothing about images of other registries.
- **The image's digest.** Tags move, so the plugin looks up software by digest only. For a tag, it finds the digest first.

## Which SBOM it takes

It takes the first it can read:

1. The one that Docker Buildx stored with the image.
2. The newest one attached to the image: an SBOM, a Sigstore bundle, or Harbor's.
3. The one in cosign's older `.att` and `.sbom` tags.

An image for several platforms is read for `linux/amd64`, or else for its first platform.

It reads SPDX 2.2 and 2.3, and CycloneDX 1.4 to 1.7, as JSON.

> [!IMPORTANT]
> The plugin doesn't check signatures. It checks that the SBOM is the one the registry names, and that an attestation is about this image. Whoever can push to the repository can also attach an SBOM, so limit who can.

## When it looks again

An image with a digest never changes, so the plugin keeps what it read. Your registry can be away, and the software is still known.

| The image | Is read again |
|---|---|
| Has an SBOM | After 7 days, in case a better one was attached |
| Has none, or it can't be read | Each hour on the first day, then daily |
| Is in a registry that is away | At the next question |
| Is asked about by nobody for 90 days | Its software is forgotten |

After `429 Too Many Requests`, the plugin leaves the registry alone for as long as it asks, and at least 5 minutes.

## Why software is missing

| Reason | What to do |
|---|---|
| `no_software` | [Give the image an SBOM](#give-your-images-an-sbom). Helm charts and other artifacts have none. |
| `unreadable` | The SBOM is over 32 MiB, or in another format. |
| `refused` | Check the registry's `read`. An ECR registry needs [`source: aws`](tags.md#amazon-ecr). |
| `not_found` | The image was deleted from the registry. |
| `unavailable` | The registry is away or busy. The log has the error. |
| `pending` | It is being read. Ask again soon. |

If a build with Docker Buildx has an SBOM and the plugin finds none, look at the digest. It must be the one of the whole image, as `docker buildx imagetools inspect` shows it, not the one of a single platform.
