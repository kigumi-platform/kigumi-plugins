.PHONY: build test

build:
	go build -o bin/notify-email .
	# The manifest next to the binary, for kigumi validate.
	bin/notify-email --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
