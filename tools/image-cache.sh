#!/bin/bash
# Keeps what Go downloaded and built in the Dockerfile's cache mounts between
# CI runs, which start with an empty builder:
#   tools/image-cache.sh load cache.tar   before make bundle
#   tools/image-cache.sh save cache.tar   after it
# The images of a release are built without it.
set -euo pipefail
file=${2:?image-cache.sh needs load or save, and a file}
dir=$(cd "$(dirname "$file")" && pwd) name=$(basename "$file")
image=$(sed -n 's/^ARG GO_IMAGE=//p' "$(dirname "$0")/../Dockerfile")
mounts='--mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build'
# NOW makes each run its own step. --no-cache would too, but it empties the mounts.
build() { docker buildx build --build-arg "NOW=$(date +%s%N)" --progress plain "$@" -f - "$(mktemp -d)"; }
case $1 in
load) build --build-context "from=$dir" --output type=cacheonly <<EOF ;;
FROM $image
ARG NOW
RUN $mounts --mount=type=bind,from=from,target=/from : "\$NOW" && tar -C / -xf "/from/$name"
EOF
save) build --output "type=local,dest=$dir" <<EOF ;;
FROM $image AS files
ARG NOW
RUN $mounts : "\$NOW" && mkdir /to && tar -C / -cf "/to/$name" go/pkg/mod root/.cache/go-build
FROM scratch
COPY --from=files /to /
EOF
*) echo "image-cache: load or save, not $1" >&2; exit 2 ;;
esac
