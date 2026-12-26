.PHONY: build test

build:
	go build -o bin/diagram-d2 .
	# The manifest next to the binary, for kigumi validate.
	bin/diagram-d2 --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
