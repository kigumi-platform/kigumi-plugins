.PHONY: build test

build:
	go build -o bin/docs-source-fs .
	# The manifest next to the binary, for kigumi validate.
	bin/docs-source-fs --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
