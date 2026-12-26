.PHONY: build test

build:
	go build -o bin/audit-sink-http .
	# The manifest next to the binary, for kigumi validate.
	bin/audit-sink-http --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
