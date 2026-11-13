.PHONY: build test

build:
	go build -o bin/catalog-dagu .
	# The manifest next to the binary, for kigumi validate.
	bin/catalog-dagu --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
