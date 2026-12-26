.PHONY: build test

build:
	go build -o bin/audit-sink-syslog .
	# The manifest next to the binary, for kigumi validate.
	bin/audit-sink-syslog --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
