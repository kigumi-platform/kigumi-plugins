.PHONY: build test

build:
	go build -o bin/catalog-fs .

test:
	go vet ./...
	go test ./...
