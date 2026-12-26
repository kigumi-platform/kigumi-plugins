.PHONY: build test

build:
	go build -o bin/catalog-source-ical .
	# The manifest next to the binary, for kigumi validate.
	bin/catalog-source-ical --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
