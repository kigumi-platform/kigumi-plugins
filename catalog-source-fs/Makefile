.PHONY: build test

build:
	go build -o bin/catalog-source-fs .

test:
	go vet ./...
	go test ./...
