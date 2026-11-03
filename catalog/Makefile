.PHONY: build test

build:
	go build -o bin/catalog .

test:
	go vet ./...
	go test ./...
