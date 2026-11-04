.PHONY: build test

build:
	go build -o bin/auth-oidc .

test:
	go vet ./...
	go test -race ./...
