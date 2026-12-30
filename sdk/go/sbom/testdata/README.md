# SBOMs of public images

Real SBOMs, so the readers are tested on what tools write. Those named `<image>-<tag>.json.gz` are the attestations the images' own builds made with BuildKit, read from Docker Hub in December 2026. The others were made of the same images with the tool in their name.

They hold only the fields `sbom` reads, to stay small. After a change to what it finds, run `go test ./sbom -update` in `sdk/go/` and look at what `want.json` says now.
