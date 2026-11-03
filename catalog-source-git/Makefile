.PHONY: build test

build:
	go build -o bin/catalog-source-git .

test:
	go vet ./...
	go test ./...
