.PHONY: build test

build:
	go build -o bin/docs-source-git .

test:
	go vet ./...
	go test ./...
