.PHONY: build test

build:
	go build -o bin/permission-rbac .

test:
	go vet ./...
	go test -race ./...
