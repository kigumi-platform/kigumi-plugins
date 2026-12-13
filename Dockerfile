# syntax=docker/dockerfile:1
# The first-party plugins as container images, from this one file:
#
#   plugin (default)  one plugin per image, chosen with --build-arg PLUGIN,
#                     run as an external plugin (plugins[].url) in a
#                     container of its own
#   bundle            kigumi core and every plugin in one image, core
#                     running the plugins it is configured to (plugins[].run)
#
# Both need kigumi core's repository as the build context named kigumi
# (--build-context kigumi=../kigumi), as each plugin's go.mod finds core's
# spec next to this repository. Build with make image / make bundle; see
# docs in ../kigumi/docs/containers.md.

# Base images are pinned by digest, so a build is the same build until the
# pins are moved on purpose. RUNTIME_IMAGE is distroless static for every
# plugin but those that run git (make image picks GIT_IMAGE for them).
ARG GO_IMAGE=docker.io/library/golang:1.27.2-bookworm@sha256:55395706e9703db746cc507abfc4eb2aea75918f8a8024e4848e2cb81004f5ad
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian12:nonroot@sha256:52dcfbabb7457ea47c82f6e13af8c8a4a1d9f7b0145142b3ecab20f2b888411d
ARG GIT_IMAGE=cgr.dev/chainguard/git:latest@sha256:98750b70d471bf502d527d398dc4c322f896842108a94ad1f52401f7f3624991

# The source: this repository at /src/kigumi-plugins and core's next to it,
# where the plugins' replace directives look.
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS source
WORKDIR /src/kigumi-plugins
COPY --from=kigumi go.mod go.sum /src/kigumi/
COPY --from=kigumi spec /src/kigumi/spec
COPY . .

# One plugin, cross-compiled (no emulation for other platforms), and its
# manifest from a build for this platform, for kigumi validate.
FROM source AS build
ARG TARGETOS TARGETARCH
ARG PLUGIN
RUN test -n "$PLUGIN" && test -f "$PLUGIN/main.go" || { echo "PLUGIN must name a plugin directory, such as --build-arg PLUGIN=catalog" >&2; exit 1; }
WORKDIR /src/kigumi-plugins/$PLUGIN
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	go build -trimpath -o /tmp/native . && /tmp/native --manifest > /out-plugin.yml && \
	CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
	go build -trimpath -ldflags "-s -w -buildid=" -o /out/plugin . && \
	mkdir -p /out/data /out/etc && mv /out-plugin.yml /out/etc/plugin.yml && chmod 0700 /out/data

# Core and every plugin, for the bundle.
FROM source AS build-all
ARG TARGETOS TARGETARCH
ARG VERSION=dev
COPY --from=kigumi . /src/kigumi
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
	set -e; mkdir -p /out/plugins /out/data; chmod 0700 /out/data; \
	cd /src/kigumi && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
		go build -trimpath -ldflags "-s -w -buildid= -X main.version=$VERSION" -o /out/kigumi ./cmd/kigumi; \
	cd /src/kigumi-plugins; for main in */main.go; do p=${main%/main.go}; \
		(cd $p && go build -trimpath -o /tmp/native . && mkdir -p /out/plugins/$p && /tmp/native --manifest > /out/plugins/$p/plugin.yml && \
		CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -buildid=" -o /out/plugins/$p/$p .) || exit 1; \
		for d in schemas examples; do [ ! -d $p/$d ] || cp -r $p/$d /out/plugins/$p/; done; done

FROM ${GIT_IMAGE} AS bundle
ARG VERSION=dev
ARG REVISION=unknown
ARG CREATED
LABEL org.opencontainers.image.title="kigumi-bundle" \
	org.opencontainers.image.description="kigumi core with every first-party plugin, run by core" \
	org.opencontainers.image.version="$VERSION" \
	org.opencontainers.image.revision="$REVISION" \
	org.opencontainers.image.created="$CREATED" \
	org.opencontainers.image.licenses="Apache-2.0" \
	org.opencontainers.image.source="https://kigumi.sadman.xyz/kigumi-plugins"
COPY --from=build-all /out/kigumi /usr/local/bin/kigumi
# Each plugin as in this repository: /usr/lib/kigumi/plugins/<name>/<name>
# for plugins[].run, its plugin.yml next to it, where kigumi validate
# looks, and its schemas and examples (such as permission-rbac's starter
# policies) for config to point at.
COPY --from=build-all /out/plugins /usr/lib/kigumi/plugins
COPY --from=build-all --chown=65532:65532 /out/data /data
COPY LICENSE NOTICE /usr/share/licenses/kigumi/
USER 65532:65532
WORKDIR /data
ENV KIGUMI_SERVER=http://127.0.0.1:8080
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=60s --retries=3 \
	CMD ["/usr/local/bin/kigumi", "plugins", "health"]
ENTRYPOINT ["/usr/local/bin/kigumi"]
CMD ["run", "-c", "/etc/kigumi/kigumi.yml"]

FROM ${RUNTIME_IMAGE} AS plugin
ARG PLUGIN
ARG VERSION=dev
ARG REVISION=unknown
ARG CREATED
LABEL org.opencontainers.image.title="kigumi-$PLUGIN" \
	org.opencontainers.image.description="kigumi plugin $PLUGIN" \
	org.opencontainers.image.version="$VERSION" \
	org.opencontainers.image.revision="$REVISION" \
	org.opencontainers.image.created="$CREATED" \
	org.opencontainers.image.licenses="Apache-2.0" \
	org.opencontainers.image.source="https://kigumi.sadman.xyz/kigumi-plugins"
COPY --from=build /out/plugin /usr/local/bin/kigumi-plugin
# The manifest the plugin prints with --manifest, for operators to keep
# with their config as plugins[].manifest.
COPY --from=build /out/etc/plugin.yml /etc/kigumi/plugin.yml
COPY --from=build --chown=65532:65532 /out/data /data
COPY LICENSE NOTICE /usr/share/licenses/kigumi/
USER 65532:65532
WORKDIR /data
# An external plugin serves where it is told; in a container, on 8080 of its
# own network namespace. KIGUMI_TOKEN, KIGUMI_CORE and KIGUMI_CONFIG come
# from the deployment.
ENV KIGUMI_LISTEN=:8080 KIGUMI_DATA_DIR=/data
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=60s --retries=3 \
	CMD ["/usr/local/bin/kigumi-plugin", "-probe"]
ENTRYPOINT ["/usr/local/bin/kigumi-plugin"]
