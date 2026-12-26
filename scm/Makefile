.PHONY: build test

build:
	go build -o bin/scm .
	# The manifest next to the binary, for kigumi validate.
	bin/scm --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
