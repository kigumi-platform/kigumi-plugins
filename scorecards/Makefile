.PHONY: build test

build:
	go build -o bin/scorecards .
	# The manifest next to the binary, for kigumi validate.
	bin/scorecards --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race -count=1 ./...
