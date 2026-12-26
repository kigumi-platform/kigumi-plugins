.PHONY: build test

build:
	go build -o bin/notifications .
	# The manifest next to the binary, for kigumi validate.
	bin/notifications --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
