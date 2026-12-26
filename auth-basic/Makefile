.PHONY: build test

build:
	go build -o bin/auth-basic .
	# The manifest next to the binary, for kigumi validate.
	bin/auth-basic --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
