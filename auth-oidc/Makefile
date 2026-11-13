.PHONY: build test

build:
	go build -o bin/auth-oidc .
	# The manifest next to the binary, for kigumi validate.
	bin/auth-oidc --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
