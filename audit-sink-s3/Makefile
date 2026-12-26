.PHONY: build test

build:
	go build -o bin/audit-sink-s3 .
	# The manifest next to the binary, for kigumi validate.
	bin/audit-sink-s3 --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
