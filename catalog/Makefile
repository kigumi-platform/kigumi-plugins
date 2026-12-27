.PHONY: build test

build:
	go build -o bin/catalog .
	# The manifest next to the binary, for kigumi validate.
	bin/catalog --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...
