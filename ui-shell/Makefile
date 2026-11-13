.PHONY: build test

build:
	go build -o bin/ui-shell .
	# The manifest next to the binary, for kigumi validate.
	bin/ui-shell --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
