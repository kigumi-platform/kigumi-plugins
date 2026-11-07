.PHONY: build test

build:
	go build -o bin/workflows .

test:
	go vet ./...
	go test -race ./...
