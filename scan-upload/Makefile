.PHONY: build test

build:
	go build -o bin/scan-upload .
	# The manifest next to the binary, for kigumi validate.
	bin/scan-upload --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...
