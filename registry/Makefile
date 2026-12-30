.PHONY: build test

build:
	go build -o bin/registry .
	# The manifest next to the binary, for kigumi validate.
	bin/registry --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...
