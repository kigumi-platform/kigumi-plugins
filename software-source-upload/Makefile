.PHONY: build test

build:
	go build -o bin/software-source-upload .
	# The manifest next to the binary, for kigumi validate.
	bin/software-source-upload --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
