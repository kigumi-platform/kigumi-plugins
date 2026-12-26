.PHONY: build test

build:
	go build -o bin/catalog-source-signins .
	# The manifest next to the binary, for kigumi validate.
	bin/catalog-source-signins --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
