.PHONY: build test

build:
	go build -o bin/end-of-life .
	# The manifest next to the binary, for kigumi validate.
	bin/end-of-life --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -count=1 -race ./...
