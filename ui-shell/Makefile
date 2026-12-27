.PHONY: build test telemetry

build:
	go build -o bin/ui-shell .
	# The manifest next to the binary, for kigumi validate.
	bin/ui-shell --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...

# Rebuilds web/telemetry.js, the browser telemetry bundle, from
# telemetry/src with the versions telemetry/package-lock.json pins; needs
# Node.js and the npm registry. The bundle is committed, so building the
# plugin needs neither.
telemetry:
	cd telemetry && npm ci --no-audit --no-fund && node build.mjs
