.PHONY: build test

build:
	go build -o bin/auth-basic .

test:
	go vet ./...
	go test ./...
