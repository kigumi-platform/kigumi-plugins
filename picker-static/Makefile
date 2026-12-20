.PHONY: build test

build:
	go build -o bin/picker-static .
	# The manifest next to the binary, for kigumi validate.
	bin/picker-static --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
