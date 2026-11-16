.PHONY: build test

build:
	go build -o bin/calendar .
	# The manifest next to the binary, for kigumi validate.
	bin/calendar --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
