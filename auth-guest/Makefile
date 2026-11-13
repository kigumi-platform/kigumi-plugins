.PHONY: build test

build:
	go build -o bin/auth-guest .
	# The manifest next to the binary, for kigumi validate.
	bin/auth-guest --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
