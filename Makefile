# Runs the same target in every plugin directory that has a Makefile.
# With no plugin directories, each target does nothing and succeeds.
PLUGINS := $(patsubst %/Makefile,%,$(wildcard */Makefile))

.PHONY: mod race-check cache-check build test fmt agents docs-check docs-lint docs-lint-update images-check smoke smoke-postgres demo dev monitoring monitoring-stop image images bundle image-push compose-smoke helm-smoke checks test-shard image-shard scan scan-vuln scan-secrets scan-code scan-image release release-check load changelog changes-check

# The plugins build apart, so make -j builds them at once.
build: $(PLUGINS:%=build/%)

build/%:
	@echo "==> $*: build"
	@$(MAKE) -C $* build

# agents fails when AGENTS.md names a make target, a layout path or a file
# that does not exist, so it is updated with the change that breaks it.
agents:
	@fail=0; \
	for t in $$(sed -n 's/^make \([a-z-]*\).*/\1/p' AGENTS.md); do \
		grep -Eq "^([a-z/%-]+ )*$$t( [a-z/%-]+)*:" Makefile || { echo "AGENTS.md: no make target $$t"; fail=1; }; done; \
	for p in $$(sed -n 's/^| `\([^`<]*\)` |.*/\1/p' AGENTS.md) \
		$$(grep -o '`[a-z][a-z0-9_./-]*\.\(md\|go\|yml\)`' AGENTS.md | tr -d '`'); do \
		[ -e "$$p" ] || { echo "AGENTS.md: no such path $$p"; fail=1; }; \
		! git check-ignore -q "$$p" || { echo "AGENTS.md: .gitignore leaves out $$p"; fail=1; }; done; \
	exit $$fail

# docs-check fails when a plugin with a data directory is missing from
# guides/backup.md, or a doc says kigumi is compliant or certified, the
# words only quoted (as in AGENTS.md's rule): organisations are
# certified, not software (see kigumi's docs/compliance.md).
docs-check:
	@fail=0; \
	for p in $$(grep -l KIGUMI_DATA_DIR $$(git ls-files '*.go' | grep -v '_test.go$$' | grep -v -e '^examples/' -e '^sdk/') | cut -d/ -f1 | sort -u); do \
		grep -q "^| \`$$p\` |" guides/backup.md || { echo "guides/backup.md: no row for $$p, which keeps a data directory"; fail=1; }; done; \
	if git ls-files '*.md' | xargs grep -n -i -E '(^|[^"a-z-])(compliant|certified|certification[a-z]*|compliance-ready)([^"a-z]|$$)'; then \
		echo "say what kigumi supports, never that it is compliant or certified"; fail=1; fi; \
	exit $$fail

# docs-lint fails on a link that leads nowhere, and on text harder to read
# than kigumi's docs/STYLE.md allows. docs-lint-floors.txt holds what older
# pages still have: it only goes down, with docs-lint-update. The check is
# kigumi's, checked out next to this repository as the plugins' go.mod need.
DOCSLINT = go build -C ../kigumi -o $(CURDIR)/bin/docslint ./tools/docslint && \
	bin/docslint -floors docs-lint-floors.txt

docs-lint:
	@$(DOCSLINT) $$(git ls-files -co --exclude-standard '*.md')

docs-lint-update:
	@$(DOCSLINT) -update $$(git ls-files -co --exclude-standard '*.md')

# fmt fails on any tracked Go file gofmt would change, the sdk and examples
# included, which have no Makefile of their own.
fmt:
	@out=$$(gofmt -l $$(git ls-files '*.go')); \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

# mod fails on a go.mod or go.sum that go mod tidy would change, checked
# without a go.work: a workspace hides missing sums, which then break
# building a plugin on its own (make demo, images).
mod:
	@fail=0; for m in $$(git ls-files '*go.mod' | xargs -n1 dirname); do \
		out=$$(cd $$m && GOWORK=off go mod tidy -diff 2>&1) || { echo "go mod tidy needed in $$m:"; echo "$$out" | head -20; fail=1; }; \
	done; exit $$fail

# race-check fails on a Makefile that runs Go tests without -race: plugins
# answer many people at once, and a race shows only when it is looked for.
race-check:
	@if grep -n 'go test' */Makefile sdk/go/Makefile | grep -v -e '-race'; then echo "run go test with -race"; exit 1; fi

# cache-check fails on a module whose tests read files outside it, such as a
# guide or another plugin, without -count=1. Go does not see those files
# change, so a cached pass would hide a doc that no longer matches.
cache-check:
	@fail=0; for m in $(filter-out sdk,$(PLUGINS)) sdk/go; do \
		[ -f $$m/Makefile ] && ! grep -q 'go test.*-count=1' $$m/Makefile || continue; \
		for f in $$(git ls-files "$$m/*_test.go"); do \
			grep -q 'WalkDir("\.\."' $$f && { echo "$$f reads outside its module: run go test with -count=1 in $$m/Makefile"; fail=1; }; \
			for p in $$(grep -oE '"(\.\./)+[a-zA-Z][^" ]*"' $$f | tr -d '"'); do \
				[ -e "$$(dirname $$f)/$$p" ] || continue; \
				case "$$(realpath -m --relative-to=$$m $$(dirname $$f)/$$p)" in ../*) \
					echo "$$f reads $$p: run go test with -count=1 in $$m/Makefile"; fail=1;; esac; done; done; done; \
	exit $$fail

checks: fmt mod race-check cache-check agents docs-check docs-lint images-check changes-check

test: checks
	@for p in $(PLUGINS); do $(MAKE) --no-print-directory test/$$p || exit 1; done

test/%:
	@echo "==> $*: test"
	@$(MAKE) -C $* test

# CI runs the tests, and builds the images, on several machines: SHARD=2/4 is
# the second of four.
shard = $(shell echo $(1) | tr ' ' '\n' | awk -v s=$(SHARD) 'BEGIN {split(s, a, "/")} NR % a[2] == a[1] % a[2]')

test-shard:
	@test -n "$(SHARD)" || { echo "test-shard: set SHARD, such as SHARD=1/4" >&2; exit 1; }
	@$(MAKE) --no-print-directory -k $(addprefix test/,$(call shard,$(PLUGINS)))

image-shard:
	@test -n "$(SHARD)" || { echo "image-shard: set SHARD, such as SHARD=1/6" >&2; exit 1; }
	@echo $(call shard,$(IMAGE_PLUGINS))

# Both run kigumi from KIGUMI, else built from ../kigumi, else from PATH.

# Runs the demo: every plugin, sample data and test users at
# http://127.0.0.1:8080. Ctrl-C stops it. See examples/demo/README.md.
demo:
	examples/demo/run.sh

# The demo, for changing plugins: each is built and restarted when its source
# or the SDK is saved, and open pages reload (kigumi dev).
dev:
	DEMO_COMMAND=dev examples/demo/run.sh

# Runs the demo with the contract check in enforce mode, drives every plugin
# through it and fails on any contract violation. Needs the demo's ports
# free. See examples/demo/smoke.sh.
smoke:
	examples/demo/smoke.sh

# The same with plugins' records in PostgreSQL, in a container it starts and
# removes: podman, else docker.
smoke-postgres:
	examples/demo/smoke.sh postgres

# Starts Prometheus, with kigumi's alert and SLO rules, and Grafana, with
# kigumi's dashboard, for the demo: podman or docker, Linux only, on
# 127.0.0.1:9090 and 127.0.0.1:3000. See examples/demo/monitoring.sh.
monitoring:
	examples/demo/monitoring.sh

monitoring-stop:
	examples/demo/monitoring.sh stop

# Container images, from the one Dockerfile (see ../kigumi/docs/containers.md):
#   make image PLUGIN=catalog   one plugin, for this machine's platform, loaded
#   make images                 every plugin
#   make bundle                 kigumi core and every plugin in one image
#   make image-push PLUGIN=...  one plugin, or BUNDLE=1, for PLATFORMS, pushed
#                               to REGISTRY
# They use docker buildx when it is installed, else podman, and need kigumi
# core's repository at KIGUMI_DIR. A plugin's image is tagged with its
# manifest's version and the commit, such as 0.1.0-1a2b3c4d5e6f, and a local
# build also as :local, which examples/compose uses.
IMAGE_PLUGINS := $(patsubst %/main.go,%,$(wildcard */main.go))
# The plugins that run git get an image with git and ssh in it.
GIT_PLUGINS := catalog-source-git docs-source-git
GIT_IMAGE := $(shell sed -n 's/^ARG GIT_IMAGE=//p' Dockerfile)
KIGUMI_DIR ?= ../kigumi
REGISTRY ?= localhost
PLATFORMS ?= linux/amd64,linux/arm64
REVISION := $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
COMMIT := $(shell git rev-parse --short=12 HEAD 2>/dev/null)$(shell git diff --quiet HEAD -- 2>/dev/null || echo -dirty)
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct 2>/dev/null || echo 0)
BUILDER ?= $(shell docker buildx version >/dev/null 2>&1 && echo buildx || { command -v podman >/dev/null && echo podman; })
plugin_version = $(shell sed -n 's/^[[:space:]]*pluginVersion[[:space:]]*= "\(.*\)"/\1/p' $(1)/*.go | head -1)
repo_of = $(shell echo "$(1)" | sed 's/:[^:/]*$$//')
# A release sets VERSION, which then is every image's tag.
image_ref = $(REGISTRY)/kigumi-$(1):$(or $(VERSION),$(call plugin_version,$(1))-$(COMMIT))
bundle_version = $(or $(VERSION),dev-$(COMMIT))
BUNDLE_REF ?= $(REGISTRY)/kigumi-bundle:$(bundle_version)
image_args = --build-context kigumi=$(KIGUMI_DIR) --build-arg REVISION=$(REVISION) \
	--build-arg CREATED=$(shell date -u -d @$(SOURCE_DATE_EPOCH) +%Y-%m-%dT%H:%M:%SZ) \
	--build-arg SOURCE_DATE_EPOCH=$(SOURCE_DATE_EPOCH)
plugin_args = --build-arg PLUGIN=$(1) --build-arg VERSION=$(or $(VERSION),$(call plugin_version,$(1))) \
	$(if $(filter $(1),$(GIT_PLUGINS)),--build-arg RUNTIME_IMAGE=$(GIT_IMAGE))
ifeq ($(BUILDER),buildx)
build_local = docker buildx build --load $(image_args) $(2) -t $(1) -t $(call repo_of,$(1)):local .
build_push = docker buildx build --push --platform $(PLATFORMS) --sbom=true --provenance=mode=max $(image_args) $(2) -t $(1) .
else
build_local = podman build --format docker --source-date-epoch $(SOURCE_DATE_EPOCH) --rewrite-timestamp $(image_args) $(2) -t $(1) -t $(call repo_of,$(1)):local .
build_push = podman build --format docker --source-date-epoch $(SOURCE_DATE_EPOCH) --rewrite-timestamp --platform $(PLATFORMS) $(image_args) $(2) --manifest $(1) . && podman manifest push --all $(1) docker://$(1)
endif

image-tools:
	@test -n "$(BUILDER)" || { echo "needs docker buildx or podman" >&2; exit 1; }
	@test -f $(KIGUMI_DIR)/spec/go.mod || { echo "kigumi core not found at $(KIGUMI_DIR); set KIGUMI_DIR" >&2; exit 1; }

image: image-tools
	@test -n "$(PLUGIN)" && test -f "$(PLUGIN)/main.go" || { echo "image: PLUGIN must name a plugin, such as PLUGIN=catalog" >&2; exit 1; }
	$(call build_local,$(call image_ref,$(PLUGIN)),--target plugin $(call plugin_args,$(PLUGIN)))
	@echo "image: $(call image_ref,$(PLUGIN))"

images: image-tools
	@for p in $(IMAGE_PLUGINS); do $(MAKE) --no-print-directory image PLUGIN=$$p || exit 1; done

bundle: image-tools
	$(call build_local,$(BUNDLE_REF),--target bundle --build-arg VERSION=$(bundle_version))
	@echo "image: $(BUNDLE_REF)"

image-push: image-tools
	@test "$(REGISTRY)" != localhost || { echo "image-push: set REGISTRY, such as REGISTRY=ghcr.io/acme" >&2; exit 1; }
ifdef BUNDLE
	$(call build_push,$(BUNDLE_REF),--target bundle --build-arg VERSION=$(bundle_version))
else
	@test -n "$(PLUGIN)" && test -f "$(PLUGIN)/main.go" || { echo "image-push: PLUGIN must name a plugin, or set BUNDLE=1" >&2; exit 1; }
	$(call build_push,$(call image_ref,$(PLUGIN)),--target plugin $(call plugin_args,$(PLUGIN)))
endif

# images-check fails when a plugin would not build right from the shared
# Dockerfile: a build recipe other than go build and --manifest, a plugin
# that runs git missing from GIT_PLUGINS (its image would have no git), or
# no version to tag with. That each runs in a container (-probe,
# KIGUMI_TOKEN_FILE) sdk/go's TestPluginsRunInContainers checks.
images-check:
	@fail=0; for p in $(IMAGE_PLUGINS); do \
		recipe=$$(sed -n '/^build:/,/^$$/p' $$p/Makefile | grep -v '^build:\|^$$\|^[[:space:]]*#' | sed "s|$$p|<P>|g" | tr -d '\t'); \
		[ "$$recipe" = "$$(printf 'go build -o bin/<P> .\nbin/<P> --manifest > bin/plugin.yml')" ] || { echo "$$p: build recipe differs from the Dockerfile's"; fail=1; }; \
		if grep -qE 'exec\.Command(Context)?\((ctx, )?"git"' $$(ls $$p/*.go | grep -v _test.go); then \
			echo " $(GIT_PLUGINS) " | grep -q " $$p " || { echo "$$p: runs git but is not in GIT_PLUGINS"; fail=1; }; fi; \
		[ -n "$$(sed -n 's/^[[:space:]]*pluginVersion[[:space:]]*= "\(.*\)"/\1/p' $$p/*.go | head -1)" ] || { echo "$$p: no pluginVersion to tag its image with"; fail=1; }; \
	done; exit $$fail

# compose-smoke runs examples/compose from the images built here and checks
# it as its README says; build them first with make bundle and make image
# PLUGIN=api-docs.
compose-smoke:
	KIGUMI_BUNDLE_IMAGE=localhost/kigumi-bundle:local KIGUMI_API_DOCS_IMAGE=localhost/kigumi-api-docs:local examples/compose/smoke.sh

# helm-smoke installs core's Helm chart with examples/kubernetes on the
# minikube that is running, and breaks it while it is used; build the image
# first with make bundle. It works in namespaces of its own.
helm-smoke:
	KIGUMI_DIR=$(abspath $(KIGUMI_DIR)) examples/kubernetes/smoke.sh

# failover runs examples/ha from the image built here and breaks it, one part
# after another, while it is used; build it first with make bundle. It needs
# docker compose or podman compose, and takes about 5 minutes.
failover:
	cd examples/ha/failover && go build -o bin/failover .
	cd examples/ha && KIGUMI_BUNDLE_IMAGE=localhost/kigumi-bundle:local failover/bin/failover $(FAILOVER_ARGS)

# load measures kigumi with a made-up company and many people using it, and
# fails when it misses a goal: LOAD_ARGS="-entities 10000" for a larger one.
# It needs podman or docker, for a PostgreSQL of its own, and takes about 5
# minutes. See examples/load/README.md.
load: build
	$(MAKE) -C $(KIGUMI_DIR) build
	cd examples/load && go vet . && go test . && go build -o bin/load .
	cd examples/load && bin/load -kigumi $(abspath $(KIGUMI_DIR))/bin/kigumi $(LOAD_ARGS)

# scan looks for security problems: known vulnerabilities, secrets in the
# history and insecure code. scan-image checks an image built here. They need
# podman or docker; tools/scan.sh says what each does.
scan: scan-vuln scan-secrets scan-code

scan-vuln scan-secrets scan-code:
	$(KIGUMI_DIR)/tools/scan.sh $(@:scan-%=%)

scan-image:
	$(KIGUMI_DIR)/tools/scan.sh image $(IMAGE)

# release-check makes a release in a temporary folder and installs it with go
# install, which refuses what a build here accepts. RUN="make smoke" runs that
# in it. release VERSION=1.2.3 makes the real commit and tags, and prints what to
# push. See CONTRIBUTING.md.
# changelog VERSION=1.2.3 moves the notes in changes/ into CHANGELOG.md, before a
# release. changes-check reads them; with SINCE=<commit>, every commit after it
# that changes what is released needs a note.
CHANGELOG = go build -C $(KIGUMI_DIR) -o $(CURDIR)/bin/changelog ./tools/changelog && bin/changelog

changelog:
	@$(CHANGELOG) release "$(VERSION)"

changes-check:
	@$(CHANGELOG) check
	@$(if $(SINCE),bin/changelog commits $(SINCE)..HEAD)

release:
	@KIGUMI_DIR=$(KIGUMI_DIR) $(KIGUMI_DIR)/tools/release.sh "$(VERSION)"

release-check:
	@KIGUMI_DIR=$(KIGUMI_DIR) $(KIGUMI_DIR)/tools/release.sh --check $(RUN)
