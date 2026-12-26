.PHONY: build test

build:
	go build -o bin/catalog-source-git .
	# The manifest next to the binary, for kigumi validate.
	bin/catalog-source-git --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
