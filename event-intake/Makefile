.PHONY: build test

build:
	go build -o bin/event-intake .
	# The manifest next to the binary, for kigumi validate.
	bin/event-intake --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...
