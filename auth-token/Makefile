.PHONY: build test

build:
	go build -o bin/auth-token .
	# The manifest next to the binary, for kigumi validate.
	bin/auth-token --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
