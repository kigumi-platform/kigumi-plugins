.PHONY: build test

build:
	go build -o bin/software-source-prometheus .
	# The manifest next to the binary, for kigumi validate.
	bin/software-source-prometheus --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
