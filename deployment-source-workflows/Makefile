.PHONY: build test

build:
	go build -o bin/deployment-source-workflows .
	# The manifest next to the binary, for kigumi validate.
	bin/deployment-source-workflows --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
