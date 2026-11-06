.PHONY: build test

build:
	go build -o bin/catalog-dagu .

test:
	go vet ./...
	go test -race ./...
