.PHONY: build test

build:
	go build -o bin/secret-store-vault .
	# The manifest next to the binary, for kigumi validate.
	bin/secret-store-vault --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
