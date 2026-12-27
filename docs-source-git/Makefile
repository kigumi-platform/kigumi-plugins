.PHONY: build test

build:
	go build -o bin/docs-source-git .
	# The manifest next to the binary, for kigumi validate.
	bin/docs-source-git --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...
