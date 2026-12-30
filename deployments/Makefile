.PHONY: build test

build:
	go build -o bin/deployments .
	# The manifest next to the binary, for kigumi validate.
	bin/deployments --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...
