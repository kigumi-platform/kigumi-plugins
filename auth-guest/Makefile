.PHONY: build test

build:
	go build -o bin/auth-guest .

test:
	go vet ./...
	go test -race ./...
