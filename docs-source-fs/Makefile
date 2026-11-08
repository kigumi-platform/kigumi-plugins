.PHONY: build test

build:
	go build -o bin/docs-source-fs .

test:
	go vet ./...
	go test ./...
