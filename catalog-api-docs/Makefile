.PHONY: build test scalar

build:
	go build -o bin/catalog-api-docs .
	# The manifest next to the binary, for kigumi validate.
	bin/catalog-api-docs --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...

# scalar replaces the vendored Scalar bundle with SCALAR_VERSION from npm.
SCALAR_VERSION ?= 1.75.0
scalar:
	tmp=$$(mktemp -d) && cd $$tmp && npm pack --silent @scalar/api-reference@$(SCALAR_VERSION) >/dev/null && \
	tar xzf scalar-api-reference-$(SCALAR_VERSION).tgz && \
	cp package/dist/browser/standalone.js $(CURDIR)/web/scalar/standalone.js && rm -rf $$tmp
	sed -i 's/^@scalar\/api-reference [^ ]*/@scalar\/api-reference $(SCALAR_VERSION)/' web/scalar/VERSION
