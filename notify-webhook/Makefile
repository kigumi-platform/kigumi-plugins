.PHONY: build test

build:
	go build -o bin/notify-webhook .
	# The manifest next to the binary, for kigumi validate.
	bin/notify-webhook --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
