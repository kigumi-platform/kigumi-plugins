.PHONY: build test

build:
	go build -o bin/audit .
	# The manifest next to the binary, for kigumi validate.
	bin/audit --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
