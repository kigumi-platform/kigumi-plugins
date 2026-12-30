.PHONY: build test

build:
	go build -o bin/workflows .
	# The manifest next to the binary, for kigumi validate.
	bin/workflows --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...
