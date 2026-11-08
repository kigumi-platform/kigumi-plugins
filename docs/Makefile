.PHONY: build test

build:
	go build -o bin/docs .

test:
	go vet ./...
	go test -race ./...
