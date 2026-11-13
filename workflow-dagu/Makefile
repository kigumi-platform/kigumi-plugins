.PHONY: build test

build:
	go build -o bin/workflow-dagu .
	# The manifest next to the binary, for kigumi validate.
	bin/workflow-dagu --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
