.PHONY: build test

build:
	go build -o bin/catalog-defaults .
	# The manifest next to the binary, for kigumi validate.
	bin/catalog-defaults --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
