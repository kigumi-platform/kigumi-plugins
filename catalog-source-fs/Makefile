.PHONY: build test

build:
	go build -o bin/catalog-source-fs .
	# The manifest next to the binary, for kigumi validate.
	bin/catalog-source-fs --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
