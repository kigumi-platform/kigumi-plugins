.PHONY: build test

build:
	go build -o bin/catalog-validation .
	# The manifest next to the binary, for kigumi validate.
	bin/catalog-validation --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
