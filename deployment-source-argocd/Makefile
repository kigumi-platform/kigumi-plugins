.PHONY: build test

build:
	go build -o bin/deployment-source-argocd .
	# The manifest next to the binary, for kigumi validate.
	bin/deployment-source-argocd --manifest > bin/plugin.yml

test:
	go vet ./...
	go test -race ./...
