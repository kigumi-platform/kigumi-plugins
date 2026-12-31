.PHONY: build test

build:
	go build -o bin/security .
	# The manifest next to the binary, for kigumi validate.
	bin/security --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -count=1 -race ./...
