.PHONY: build test

build:
	go build -o bin/secrets .
	# The manifest next to the binary, for kigumi validate.
	bin/secrets --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
