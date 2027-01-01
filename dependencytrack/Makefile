.PHONY: build test

build:
	go build -o bin/dependencytrack .
	# The manifest next to the binary, for kigumi validate.
	bin/dependencytrack --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
